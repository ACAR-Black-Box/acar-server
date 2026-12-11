package recordings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/segments"
)

// TrashTime is how long a Recording deleted waits in the Trash before the
// server purges it (ADR 0006).
const TrashTime = 7 * 24 * time.Hour

// ErrRecordingPurged refuses what a phone sends for a Recording purged: the
// server keeps its id for good, so that it never comes back (ADR 0006).
var ErrRecordingPurged = errors.New("recording purged")

// PurgeAt is when a Recording deleted at deletedAt is purged.
func PurgeAt(deletedAt time.Time) time.Time { return deletedAt.Add(TrashTime) }

// Delete puts the Recording id in the Trash, whatever its Reception status:
// it leaves the list, and the server purges it after TrashTime unless an
// Admin restores it. by is an Account. Deleting it again changes nothing.
func (s *Service) Delete(ctx context.Context, id segments.RecordingID, by audit.Actor) error {
	return s.mark(ctx, id, by, true)
}

// Restore takes the Recording id out of the Trash, with every Segment it
// has, those received meanwhile included. Restoring it again changes nothing.
func (s *Service) Restore(ctx context.Context, id segments.RecordingID, by audit.Actor) error {
	return s.mark(ctx, id, by, false)
}

func (s *Service) mark(ctx context.Context, id segments.RecordingID, by audit.Actor, deleted bool) error {
	rec, _, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	now := s.now()
	query, action, msg := "UPDATE recordings SET deleted_at = ?, deleted_by = ? WHERE uuid = ? AND deleted_at IS NULL",
		audit.Deletion, "recording deleted"
	args := []any{now.Unix(), by.AccountID, id.String()}
	if !deleted {
		query, action, msg = "UPDATE recordings SET deleted_at = NULL, deleted_by = NULL WHERE uuid = ? AND deleted_at IS NOT NULL",
			audit.Restoration, "recording restored"
		args = []any{id.String()}
	}
	changed := false
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		changed = true
		_, err = audit.Record(ctx, tx, audit.Entry{At: now, Actor: by, Action: action, Target: rec.Target()})
		return err
	})
	if err != nil {
		return err
	}
	if changed {
		s.logger.Info(msg, "recording", id.String(), "by", by.Name)
	}
	return nil
}

// Target is the Recording as the audit log keeps it.
func (r Recording) Target() audit.Target {
	return audit.Recording(r.ID.String(), r.StartedAt, r.DeviceName)
}

// Trash lists the Recordings deleted, the latest Deletion first.
func (s *Service) Trash(ctx context.Context) ([]Recording, error) {
	rows, err := s.db.QueryContext(ctx, selectRecordings+" WHERE r.deleted_at IS NOT NULL ORDER BY r.deleted_at DESC, r.id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Recording
	for rows.Next() {
		r, _, err := scanRecording(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// Purge does away for good with the Recordings deleted TrashTime ago or
// more: their rows and their Segments' files go, their ids stay. It runs at
// startup, then regularly; a stop in the middle leaves at worst a folder,
// which the next start removes.
func (s *Service) Purge(ctx context.Context) error {
	cutoff := s.now().Add(-TrashTime).Unix()
	rows, err := s.db.QueryContext(ctx, "SELECT uuid FROM recordings WHERE deleted_at <= ?", cutoff)
	if err != nil {
		return err
	}
	var due []segments.RecordingID
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			rows.Close()
			return err
		}
		id, err := segments.ParseRecordingID(uuid)
		if err != nil {
			rows.Close()
			return err
		}
		due = append(due, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range due {
		if err := s.purge(ctx, id, cutoff); err != nil {
			return fmt.Errorf("purging recording %s: %w", id, err)
		}
	}
	return nil
}

// purge purges the Recording id if it is still in the Trash since cutoff:
// a Restoration since it was found due saves it.
func (s *Service) purge(ctx context.Context, id segments.RecordingID, cutoff int64) error {
	defer s.locks.lock(id)() // no Segment of it is being kept meanwhile
	rec, recID, err := s.get(ctx, id)
	if errors.Is(err, ErrNoRecording) {
		return nil
	} else if err != nil {
		return err
	}
	now := s.now()
	due := false
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Written first, to hold the database: no Restoration comes between.
		res, err := tx.ExecContext(ctx, "UPDATE recordings SET deleted_at = deleted_at WHERE id = ? AND deleted_at <= ?", recID, cutoff)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		due = true
		if _, err := tx.ExecContext(ctx, "DELETE FROM segments WHERE recording_id = ?", recID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM recordings WHERE id = ?", recID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO purged_recordings (uuid, purged_at) VALUES (?, ?)", id.String(), now.Unix()); err != nil {
			return err
		}
		_, err = audit.Record(ctx, tx, audit.Entry{At: now, Actor: audit.Server, Action: audit.Purge, Target: rec.Target()})
		return err
	})
	if err != nil || !due {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.dir, id.String())); err != nil {
		return err
	}
	s.logger.Info("recording purged", "recording", id.String())
	return nil
}

// removePurgedFolders removes the folders of Recordings already purged,
// which a stop in the middle of a Purge left behind.
func (s *Service) removePurgedFolders(ctx context.Context) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, err := segments.ParseRecordingID(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		purged, err := s.purged(ctx, id)
		if err != nil {
			return err
		}
		if purged {
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				return err
			}
			s.logger.Info("folder of a purged recording removed", "recording", id.String())
		}
	}
	return nil
}

// purged reports whether the Recording id was purged.
func (s *Service) purged(ctx context.Context, id segments.RecordingID) (bool, error) {
	var purged bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM purged_recordings WHERE uuid = ?)", id.String()).Scan(&purged)
	return purged, err
}

// Present reports, among the Recordings of uuids, those the server still has.
func (s *Service) Present(ctx context.Context, uuids []string) (map[string]bool, error) {
	present := map[string]bool{}
	for _, uuid := range uuids {
		if present[uuid] {
			continue
		}
		var ok bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM recordings WHERE uuid = ?)", uuid).Scan(&ok); err != nil {
			return nil, err
		}
		present[uuid] = ok
	}
	return present, nil
}
