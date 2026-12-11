package recordings

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// ReceptionStatus is what the server holds of a Recording.
type ReceptionStatus string

const (
	Receiving  ReceptionStatus = "receiving"  // no end received: there may be more to come
	Complete   ReceptionStatus = "complete"   // end received, and every Segment it announces
	Incomplete ReceptionStatus = "incomplete" // end received, some Segments missing
)

// Recording is a Recording as the list and the playback page show it.
type Recording struct {
	ID              segments.RecordingID
	DeviceID        int64
	DeviceName      string
	DeviceRevokedAt time.Time // zero while the Device may upload
	Mode            segments.Mode
	// StartedAt is when the capture of its lowest Segment received started,
	// by the phone's clock; without any Segment, when the server created it.
	StartedAt     time.Time
	Duration      time.Duration // of its timeline, holes included
	Status        ReceptionStatus
	End           EndStatus // empty until received
	Received      int64     // Segments received, altered ones included
	Missing       int64
	Altered       int64
	LastSegmentAt time.Time // reception of its latest Segment; zero if none
	DeletedAt     time.Time // zero unless in the Trash
	DeletedBy     string    // the username of the Admin who deleted it
}

// Deleted reports whether the Recording is in the Trash.
func (r Recording) Deleted() bool { return !r.DeletedAt.IsZero() }

// querier is the database or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// segmentRows reads the Segments of the Recording recID, by number.
func segmentRows(ctx context.Context, q querier, recID int64) ([]segmentRow, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT number, captured_at, media, altered_at IS NOT NULL FROM segments WHERE recording_id = ? ORDER BY number", recID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []segmentRow
	for rows.Next() {
		var r segmentRow
		var m *string
		if err := rows.Scan(&r.number, &r.capturedAt, &m, &r.altered); err != nil {
			return nil, err
		}
		r.media = parseMedia(m)
		list = append(list, r)
	}
	return list, rows.Err()
}

// endOf reads the end of the Recording recID, nil until received.
func endOf(ctx context.Context, q querier, recID int64) (*End, error) {
	var status sql.NullString
	var count sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT end_status, end_segments FROM recordings WHERE id = ?", recID).
		Scan(&status, &count); err != nil {
		return nil, err
	}
	if !status.Valid {
		return nil, nil
	}
	return &End{Status: EndStatus(status.String), Segments: count.Int64}, nil
}

// refreshSummary brings the summary of the Recording recID up to date with
// its Segments and its end.
func refreshSummary(ctx context.Context, q querier, recID int64) error {
	rows, err := segmentRows(ctx, q, recID)
	if err != nil {
		return err
	}
	end, err := endOf(ctx, q, recID)
	if err != nil {
		return err
	}
	tl := buildTimeline(rows, end)
	_, err = q.ExecContext(ctx, `
		UPDATE recordings SET
			started_at = COALESCE((SELECT captured_at FROM segments WHERE recording_id = recordings.id ORDER BY number LIMIT 1), started_at),
			received_segments = (SELECT COUNT(*) FROM segments WHERE recording_id = recordings.id),
			highest_segment = (SELECT MAX(number) FROM segments WHERE recording_id = recordings.id),
			altered_segments = (SELECT COUNT(*) FROM segments WHERE recording_id = recordings.id AND altered_at IS NOT NULL),
			last_segment_at = (SELECT MAX(received_at) FROM segments WHERE recording_id = recordings.id),
			duration_ms = ?
		WHERE id = ?`, tl.Duration.Milliseconds(), recID)
	return err
}

// Filter chooses Recordings in the list. Its zero value lists them all.
type Filter struct {
	DeviceID int64           // 0 for every Device
	Status   ReceptionStatus // empty for every one
	From, To time.Time       // dates from From, up to but not including To; zero for no bound
	// Before lists only the Recordings older than this one, the last of the
	// previous page.
	Before *segments.RecordingID
}

const selectRecordings = `
	SELECT r.id, r.uuid, r.device_id, d.name, COALESCE(d.revoked_at, 0), COALESCE(r.mode, 0), r.started_at,
	       r.duration_ms, r.end_status, r.end_segments, r.received_segments, r.highest_segment,
	       r.altered_segments, r.last_segment_at, COALESCE(r.deleted_at, 0), COALESCE(del.username, '')
	FROM recordings r
	JOIN devices d ON d.id = r.device_id
	LEFT JOIN accounts del ON del.id = r.deleted_by`

// List returns the Recordings f chooses, the newest first, at most limit of
// them, and whether there are more. Those in the Trash are left out.
func (s *Service) List(ctx context.Context, f Filter, limit int) (list []Recording, more bool, err error) {
	where := []string{"r.deleted_at IS NULL"}
	var args []any
	if f.DeviceID != 0 {
		where, args = append(where, "r.device_id = ?"), append(args, f.DeviceID)
	}
	switch f.Status {
	case Receiving:
		where = append(where, "r.end_status IS NULL")
	case Complete:
		where = append(where, "r.end_status IS NOT NULL AND r.received_segments >= r.end_segments")
	case Incomplete:
		where = append(where, "r.end_status IS NOT NULL AND r.received_segments < r.end_segments")
	}
	if !f.From.IsZero() {
		where, args = append(where, "r.started_at >= ?"), append(args, f.From.UnixMilli())
	}
	if !f.To.IsZero() {
		where, args = append(where, "r.started_at < ?"), append(args, f.To.UnixMilli())
	}
	if f.Before != nil {
		where = append(where, "(r.started_at, r.id) < (SELECT started_at, id FROM recordings WHERE uuid = ?)")
		args = append(args, f.Before.String())
	}
	query := selectRecordings + " WHERE " + strings.Join(where, " AND ") + " ORDER BY r.started_at DESC, r.id DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		r, _, err := scanRecording(rows)
		if err != nil {
			return nil, false, err
		}
		list = append(list, r)
	}
	if len(list) > limit {
		return list[:limit], true, rows.Err()
	}
	return list, false, rows.Err()
}

func scanRecording(row interface{ Scan(...any) error }) (Recording, int64, error) {
	var r Recording
	var recID, revokedAt, startedAt, durationMs, deletedAt int64
	var uuid string
	var endStatus sql.NullString
	var endSegments, highest, lastSegmentAt sql.NullInt64
	err := row.Scan(&recID, &uuid, &r.DeviceID, &r.DeviceName, &revokedAt, &r.Mode, &startedAt, &durationMs,
		&endStatus, &endSegments, &r.Received, &highest, &r.Altered, &lastSegmentAt, &deletedAt, &r.DeletedBy)
	if err != nil {
		return Recording{}, 0, err
	}
	if r.ID, err = segments.ParseRecordingID(uuid); err != nil {
		return Recording{}, 0, err
	}
	if revokedAt != 0 {
		r.DeviceRevokedAt = time.Unix(revokedAt, 0)
	}
	if deletedAt != 0 {
		r.DeletedAt = time.Unix(deletedAt, 0)
	}
	r.StartedAt = time.UnixMilli(startedAt)
	r.Duration = time.Duration(durationMs) * time.Millisecond
	if lastSegmentAt.Valid {
		r.LastSegmentAt = time.Unix(lastSegmentAt.Int64, 0)
	}
	switch {
	case !endStatus.Valid:
		r.Status = Receiving
		if highest.Valid {
			r.Missing = highest.Int64 + 1 - r.Received
		}
	default:
		r.End = EndStatus(endStatus.String)
		r.Missing = max(endSegments.Int64-r.Received, 0)
		r.Status = Complete
		if r.Missing > 0 {
			r.Status = Incomplete
		}
	}
	return r, recID, nil
}

// ErrNoRecording says no Recording has the id asked for.
var ErrNoRecording = errors.New("no such recording")

// Get returns the Recording id.
func (s *Service) Get(ctx context.Context, id segments.RecordingID) (Recording, error) {
	r, _, err := s.get(ctx, id)
	return r, err
}

func (s *Service) get(ctx context.Context, id segments.RecordingID) (Recording, int64, error) {
	r, recID, err := scanRecording(s.db.QueryRowContext(ctx, selectRecordings+" WHERE r.uuid = ?", id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return Recording{}, 0, ErrNoRecording
	}
	return r, recID, err
}

// Timeline returns the Recording id and its timeline, as they stand now,
// but for the Segments numbered within held (each a first and last number),
// laid out as missing even if they have arrived since: a player that opened
// the Recording while they were missing keeps the timeline it was given, as
// HLS wants (ADR 0005), until it reloads.
func (s *Service) Timeline(ctx context.Context, id segments.RecordingID, held [][2]uint32) (Recording, Timeline, error) {
	r, recID, err := s.get(ctx, id)
	if err != nil {
		return Recording{}, Timeline{}, err
	}
	all, err := segmentRows(ctx, s.db, recID)
	if err != nil {
		return Recording{}, Timeline{}, err
	}
	var rows []segmentRow
	for _, row := range all {
		if !within(row.number, held) {
			rows = append(rows, row)
		}
	}
	end, err := endOf(ctx, s.db, recID)
	if err != nil {
		return Recording{}, Timeline{}, err
	}
	return r, buildTimeline(rows, end), nil
}

func within(n uint32, ranges [][2]uint32) bool {
	for _, r := range ranges {
		if n >= r[0] && n <= r[1] {
			return true
		}
	}
	return false
}
