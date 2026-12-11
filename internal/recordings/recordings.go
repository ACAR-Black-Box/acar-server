// Package recordings keeps the Segments that Devices send, filed by
// Recording, and the ends of their Recordings. A Segment is opened with the
// server's key before it is kept, but kept as received, encrypted, byte for
// byte (ADR 0004); once kept it never changes. It lists, plays and downloads
// them, keeps the Trash and purges what has waited there long enough
// (ADR 0006). Every decision that depends on the time asks the clock it was
// given.
package recordings

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/acar-black-box/acar-server/internal/database"
	"github.com/acar-black-box/acar-server/internal/mp4"
	"github.com/acar-black-box/acar-server/internal/segments"
)

// FreeMargin is the space, in bytes, the server keeps free on the disk of its
// data directory, so that the database, logins and Revocations still work
// while Segments pour in. A Segment that would leave less is refused.
const FreeMargin = 100_000_000

const (
	dirName    = "recordings" // in the data directory
	tempPrefix = ".tmp-"      // a Segment file being written
)

// Service is the entry point of the package.
type Service struct {
	db        *database.DB
	dir       string // where Recordings are filed, one folder each
	key       hpke.PrivateKey
	now       func() time.Time
	freeSpace func(dir string) (uint64, error)
	logger    *slog.Logger
	locks     recordingLocks

	fullMu sync.Mutex
	full   bool // a Segment was refused for want of space, and none has been kept since
}

// Open readies the folder of Recordings in dataDir, throws away the Segment
// files a stop left half written, and reads the Segments kept before their
// timelines were. key opens the Segments;
// freeSpace tells how many bytes the disk holding a folder has left.
func Open(ctx context.Context, db *database.DB, dataDir string, key hpke.PrivateKey, now func() time.Time,
	freeSpace func(dir string) (uint64, error), logger *slog.Logger) (*Service, error) {
	dir := filepath.Join(dataDir, dirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := removeTempFiles(dir, logger); err != nil {
		return nil, fmt.Errorf("removing half-written Segments: %w", err)
	}
	s := &Service{db: db, dir: dir, key: key, now: now, freeSpace: freeSpace, logger: logger,
		locks: recordingLocks{held: map[segments.RecordingID]*recordingLock{}}}
	if err := s.readMedia(ctx); err != nil {
		return nil, fmt.Errorf("reading the Segments received before the server placed them on a timeline: %w", err)
	}
	if err := s.removePurgedFolders(ctx); err != nil {
		return nil, fmt.Errorf("removing the folders of purged recordings: %w", err)
	}
	if err := s.Purge(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func removeTempFiles(dir string, logger *slog.Logger) error {
	temps, err := filepath.Glob(filepath.Join(dir, "*", tempPrefix+"*"))
	if err != nil {
		return err
	}
	for _, name := range temps {
		if err := os.Remove(name); err != nil {
			return err
		}
	}
	if len(temps) > 0 {
		logger.Info("half-written segments removed", "count", len(temps))
	}
	return nil
}

var (
	// ErrRecordingConflict refuses what another Device sends for a Recording,
	// or a Segment whose mode is not that of the Recording.
	ErrRecordingConflict = errors.New("recording started by another device, or in another mode")
	// ErrSegmentConflict refuses a Segment whose number is already kept with
	// another content. The first one stays.
	ErrSegmentConflict = errors.New("another segment is kept under this number")
	// ErrBeyondEnd refuses a Segment numbered past the end of its Recording.
	ErrBeyondEnd = errors.New("segment beyond the end of its recording")
	// ErrStorageFull refuses a Segment that would leave less than FreeMargin.
	ErrStorageFull = errors.New("not enough free space")
	// ErrEndConflict refuses an end other than the one already received, or
	// one that leaves out Segments already kept. The first end stands.
	ErrEndConflict = errors.New("end contradicts the recording")
	// ErrEndInvalid refuses an end with an unknown status or a number of
	// Segments out of range.
	ErrEndInvalid = errors.New("invalid end")
)

// Receipt is what the server gives for a Segment it keeps: the SHA-256 of
// the file as received, and when the server first received it.
type Receipt struct {
	SHA256     [sha256.Size]byte
	ReceivedAt time.Time
}

// Receive keeps a Segment file sent by the Device deviceID, if it opens with
// the server's key and its Recording was not purged, and returns its Receipt. created is false when the same
// Segment was already kept: the Receipt is then the first one. Errors from
// the segments package say why a file is not a Segment the server can open.
// A Segment whose MP4 cannot be read is kept all the same, and found altered
// at once: refused, it would stay on the phone, sent again and again.
func (s *Service) Receive(ctx context.Context, deviceID int64, file []byte) (r Receipt, created bool, err error) {
	h, content, err := segments.Open(file, s.key) // the clear content is never kept (ADR 0004)
	if err != nil {
		return Receipt{}, false, err
	}
	sum := sha256.Sum256(file)
	defer s.locks.lock(h.Recording)()

	if purged, err := s.purged(ctx, h.Recording); err != nil {
		return Receipt{}, false, err
	} else if purged {
		return Receipt{}, false, ErrRecordingPurged
	}
	rec, found, err := s.find(ctx, h.Recording)
	if err != nil {
		return Receipt{}, false, err
	}
	if found {
		if rec.deviceID != deviceID || rec.mode.Valid && segments.Mode(rec.mode.Int64) != h.Mode {
			return Receipt{}, false, ErrRecordingConflict
		}
		var kept []byte
		var receivedAt int64
		err := s.db.QueryRowContext(ctx, "SELECT sha256, received_at FROM segments WHERE recording_id = ? AND number = ?",
			rec.id, h.Number).Scan(&kept, &receivedAt)
		switch {
		case err == nil && bytes.Equal(kept, sum[:]):
			return Receipt{SHA256: sum, ReceivedAt: time.Unix(receivedAt, 0)}, false, nil
		case err == nil:
			return Receipt{}, false, ErrSegmentConflict
		case !errors.Is(err, sql.ErrNoRows):
			return Receipt{}, false, err
		}
		if rec.endSegments.Valid && int64(h.Number) >= rec.endSegments.Int64 {
			return Receipt{}, false, ErrBeyondEnd
		}
	}
	if err := s.checkFreeSpace(len(file)); err != nil {
		return Receipt{}, false, err
	}
	// The file is in place before its row: a stop in between leaves a file
	// without a row, rewritten when the phone sends the Segment again, and
	// never a Receipt for a Segment that is not on disk.
	if err := s.writeSegment(h.Recording, h.Number, file); err != nil {
		return Receipt{}, false, err
	}
	now := s.now().Unix()
	var mediaJSON, alteredAt any
	if movie, err := mp4.Parse(content); err != nil {
		s.logger.Error("segment kept, but its MP4 cannot be read: it plays as altered",
			"recording", h.Recording.String(), "segment", h.Number, "err", err)
		alteredAt = now
	} else {
		b, _ := json.Marshal(mediaOf(movie))
		mediaJSON = string(b)
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		id := rec.id
		if !found {
			if err := tx.QueryRowContext(ctx,
				"INSERT INTO recordings (uuid, device_id, mode, created_at, started_at) VALUES (?, ?, ?, ?, ?) RETURNING id",
				h.Recording.String(), deviceID, h.Mode, now, now*1000).Scan(&id); err != nil {
				return err
			}
		} else if !rec.mode.Valid {
			if _, err := tx.ExecContext(ctx, "UPDATE recordings SET mode = ? WHERE id = ?", h.Mode, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO segments (recording_id, number, sha256, size, captured_at, received_at, media, altered_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, h.Number, sum[:], len(file), h.CapturedAt.UnixMilli(), now, mediaJSON, alteredAt)
		if err != nil {
			return err
		}
		return refreshSummary(ctx, tx, id)
	})
	if err != nil {
		return Receipt{}, false, err
	}
	s.markFull(false)
	return Receipt{SHA256: sum, ReceivedAt: time.Unix(now, 0)}, true, nil
}

// initKey identifies an initialization segment.
func initKey(init []byte) string {
	sum := sha256.Sum256(init)
	return hex.EncodeToString(sum[:8])
}

// checkFreeSpace refuses to write size bytes if that would leave less than
// FreeMargin. The first refusal is logged as an error, then none until a
// Segment is kept again.
func (s *Service) checkFreeSpace(size int) error {
	free, err := s.freeSpace(s.dir)
	if err != nil {
		return fmt.Errorf("reading free space: %w", err)
	}
	if free >= uint64(size)+FreeMargin {
		return nil
	}
	if s.markFull(true) {
		s.logger.Error("disk almost full: segments are refused until space is freed",
			"free_bytes", free, "margin_bytes", FreeMargin, "dir", s.dir)
	}
	return ErrStorageFull
}

// markFull records whether the disk is full, and reports whether it just became so.
func (s *Service) markFull(full bool) (becameFull bool) {
	s.fullMu.Lock()
	defer s.fullMu.Unlock()
	became := full && !s.full
	s.full = full
	return became
}

// writeSegment puts file at its place for good: written under a temporary
// name, synced to disk, then renamed, so a Segment file under its final name
// is always whole.
func (s *Service) writeSegment(id segments.RecordingID, number uint32, file []byte) error {
	dir := filepath.Join(s.dir, id.String())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails once renamed
	if _, err := tmp.Write(file); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.segmentPath(id, number)); err != nil {
		return err
	}
	// Make the new names themselves durable.
	if err := syncDir(dir); err != nil {
		return err
	}
	return syncDir(s.dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// EndStatus says how a Recording ended.
type EndStatus string

const (
	Finished    EndStatus = "finished"    // stopped by its user
	Interrupted EndStatus = "interrupted" // cut short, found by the app at its next launch
)

// End is the end of a Recording, as the phone sends it: how it ended, and
// how many Segments it has, numbered 0 to Segments-1.
type End struct {
	Status   EndStatus
	Segments int64
}

// maxSegments is the most Segments a Recording can have: their numbers are
// 32-bit.
const maxSegments = 1 << 32

// ReceiveEnd keeps the end of Recording id, sent by the Device deviceID, and
// returns it; for a Recording purged, whatever the end, ErrRecordingPurged. It may come before any Segment, and then starts the Recording.
// created is false when the same end was already kept.
func (s *Service) ReceiveEnd(ctx context.Context, deviceID int64, id segments.RecordingID, end End) (kept End, created bool, err error) {
	defer s.locks.lock(id)()
	if purged, err := s.purged(ctx, id); err != nil {
		return End{}, false, err
	} else if purged {
		return End{}, false, ErrRecordingPurged
	}
	if end.Status != Finished && end.Status != Interrupted || end.Segments < 0 || end.Segments > maxSegments {
		return End{}, false, ErrEndInvalid
	}

	rec, found, err := s.find(ctx, id)
	if err != nil {
		return End{}, false, err
	}
	if found {
		if rec.deviceID != deviceID {
			return End{}, false, ErrRecordingConflict
		}
		if rec.endStatus.Valid {
			kept := End{Status: EndStatus(rec.endStatus.String), Segments: rec.endSegments.Int64}
			if kept != end {
				return End{}, false, ErrEndConflict
			}
			return kept, false, nil
		}
		var highest sql.NullInt64
		if err := s.db.QueryRowContext(ctx, "SELECT MAX(number) FROM segments WHERE recording_id = ?", rec.id).
			Scan(&highest); err != nil {
			return End{}, false, err
		}
		if highest.Valid && end.Segments <= highest.Int64 {
			return End{}, false, ErrEndConflict
		}
	}
	now := s.now().Unix()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		recID := rec.id
		if found {
			if _, err := tx.ExecContext(ctx,
				"UPDATE recordings SET end_status = ?, end_segments = ?, end_received_at = ? WHERE id = ?",
				end.Status, end.Segments, now, rec.id); err != nil {
				return err
			}
		} else if err := tx.QueryRowContext(ctx, `
			INSERT INTO recordings (uuid, device_id, end_status, end_segments, end_received_at, created_at, started_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			id.String(), deviceID, end.Status, end.Segments, now, now, now*1000).Scan(&recID); err != nil {
			return err
		}
		return refreshSummary(ctx, tx, recID)
	})
	if err != nil {
		return End{}, false, err
	}
	return end, true, nil
}

// recordingRow is a Recording as the database has it.
type recordingRow struct {
	id          int64
	deviceID    int64
	mode        sql.NullInt64
	endStatus   sql.NullString
	endSegments sql.NullInt64
}

func (s *Service) find(ctx context.Context, id segments.RecordingID) (recordingRow, bool, error) {
	var r recordingRow
	err := s.db.QueryRowContext(ctx,
		"SELECT id, device_id, mode, end_status, end_segments FROM recordings WHERE uuid = ?", id.String()).
		Scan(&r.id, &r.deviceID, &r.mode, &r.endStatus, &r.endSegments)
	if errors.Is(err, sql.ErrNoRows) {
		return recordingRow{}, false, nil
	}
	return r, err == nil, err
}

func (s *Service) inTx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// recordingLocks lets one request at a time work on a given Recording: two
// uploads of the same Segment, or of the first Segments of a Recording, then
// get the same answers as if they had come one after the other, and a Segment
// file is never replaced while another request is about to record it.
type recordingLocks struct {
	mu   sync.Mutex
	held map[segments.RecordingID]*recordingLock
}

type recordingLock struct {
	sync.Mutex
	waiters int
}

// lock takes the lock of Recording id and returns what releases it.
func (l *recordingLocks) lock(id segments.RecordingID) (unlock func()) {
	l.mu.Lock()
	m := l.held[id]
	if m == nil {
		m = &recordingLock{}
		l.held[id] = m
	}
	m.waiters++
	l.mu.Unlock()
	m.Lock()
	return func() {
		m.Unlock()
		l.mu.Lock()
		if m.waiters--; m.waiters == 0 {
			delete(l.held, id)
		}
		l.mu.Unlock()
	}
}
