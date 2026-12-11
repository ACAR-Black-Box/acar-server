package recordings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/acar-black-box/acar-server/internal/mp4"
	"github.com/acar-black-box/acar-server/internal/segments"
)

var (
	// ErrNoSegment says the Segment asked for was not received.
	ErrNoSegment = errors.New("segment not received")
	// ErrAltered says the Segment asked for was received, but can no
	// longer be read: its file changed or is gone, or its MP4 is unreadable.
	ErrAltered = errors.New("segment altered")
)

func (s *Service) segmentPath(id segments.RecordingID, number uint32) string {
	return filepath.Join(s.dir, id.String(), fmt.Sprintf("%06d.segment", number))
}

// Read returns the MP4 of Segment number of Recording id, decrypted in
// memory once its file is checked against the SHA-256 of its Receipt; no
// clear content is ever written (ADR 0004). A Segment that fails is found
// altered for good, logged as an error, and gives ErrAltered.
func (s *Service) Read(ctx context.Context, id segments.RecordingID, number uint32) (*mp4.Movie, error) {
	var recID int64
	var sum []byte
	var altered bool
	err := s.db.QueryRowContext(ctx, `
		SELECT r.id, s.sha256, s.altered_at IS NOT NULL
		FROM segments s JOIN recordings r ON r.id = s.recording_id
		WHERE r.uuid = ? AND s.number = ?`, id.String(), number).Scan(&recID, &sum, &altered)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSegment
	} else if err != nil {
		return nil, err
	}
	if altered {
		return nil, ErrAltered
	}
	movie, reason := s.open(id, number, sum)
	if reason != nil {
		if err := s.markAltered(ctx, recID, id, number, reason); err != nil {
			return nil, err
		}
		return nil, ErrAltered
	}
	return movie, nil
}

// open reads and checks the file of a Segment, and says why it cannot be
// played if so.
func (s *Service) open(id segments.RecordingID, number uint32, sum []byte) (*mp4.Movie, error) {
	file, err := os.ReadFile(s.segmentPath(id, number))
	if err != nil {
		return nil, fmt.Errorf("reading its file: %w", err)
	}
	if got := sha256.Sum256(file); !bytes.Equal(got[:], sum) {
		return nil, errors.New("its file no longer matches the SHA-256 of its Receipt")
	}
	_, content, err := segments.Open(file, s.key)
	if err != nil {
		return nil, err
	}
	return mp4.Parse(content)
}

// markAltered keeps for good the finding that a Segment is altered, logs it,
// and brings the summary of its Recording up to date.
func (s *Service) markAltered(ctx context.Context, recID int64, id segments.RecordingID, number uint32, reason error) error {
	defer s.locks.lock(id)()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.recordAltered(ctx, tx, recID, id, number, reason); err != nil {
			return err
		}
		return refreshSummary(ctx, tx, recID)
	})
}

// recordAltered keeps the finding that a Segment is altered, and logs it.
func (s *Service) recordAltered(ctx context.Context, q querier, recID int64, id segments.RecordingID, number uint32, reason error) error {
	s.logger.Error("segment altered", "recording", id.String(), "segment", number, "err", reason)
	_, err := q.ExecContext(ctx,
		"UPDATE segments SET altered_at = ? WHERE recording_id = ? AND number = ? AND altered_at IS NULL",
		s.now().Unix(), recID, number)
	return err
}

// Arrived counts, among the Segments numbered within ranges (each a first
// and last number), those now received.
func (s *Service) Arrived(ctx context.Context, id segments.RecordingID, ranges [][2]uint32) (int64, error) {
	var total int64
	for _, r := range ranges {
		var n int64
		if err := s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM segments s JOIN recordings r ON r.id = s.recording_id
			WHERE r.uuid = ? AND s.number BETWEEN ? AND ?`, id.String(), r[0], r[1]).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// readMedia fills in what places on their timelines the Segments received
// before the server read it from their MP4 (#10): each one is opened once,
// in memory. Those that cannot be read are found altered.
func (s *Service) readMedia(ctx context.Context) error {
	type pending struct {
		recID  int64
		id     segments.RecordingID
		number uint32
		sum    []byte
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.uuid, s.number, s.sha256
		FROM segments s JOIN recordings r ON r.id = s.recording_id
		WHERE s.media IS NULL AND s.altered_at IS NULL
		ORDER BY r.id, s.number`)
	if err != nil {
		return err
	}
	var list []pending
	for rows.Next() {
		var p pending
		var uuid string
		if err := rows.Scan(&p.recID, &uuid, &p.number, &p.sum); err != nil {
			rows.Close()
			return err
		}
		if p.id, err = segments.ParseRecordingID(uuid); err != nil {
			rows.Close()
			return err
		}
		list = append(list, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	touched := map[int64]bool{}
	for _, p := range list {
		movie, reason := s.open(p.id, p.number, p.sum)
		if reason != nil {
			err = s.recordAltered(ctx, s.db, p.recID, p.id, p.number, reason)
		} else {
			b, _ := json.Marshal(mediaOf(movie))
			_, err = s.db.ExecContext(ctx, "UPDATE segments SET media = ? WHERE recording_id = ? AND number = ?",
				string(b), p.recID, p.number)
		}
		if err != nil {
			return err
		}
		touched[p.recID] = true
	}
	for recID := range touched {
		if err := refreshSummary(ctx, s.db, recID); err != nil {
			return err
		}
	}
	if len(list) > 0 {
		s.logger.Info("segments read to place them on their timelines", "segments", len(list), "recordings", len(touched))
	}
	return nil
}
