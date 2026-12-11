package recordings_test

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/database"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/segments"
	"github.com/acar-black-box/acar-server/internal/segments/segmenttest"
)

const margin = 100_000_000 // bytes the server keeps free

// fixture is a storage module on a fresh data directory, with a clock and a
// free space the test sets.
type fixture struct {
	t       *testing.T
	store   *recordings.Service
	key     hpke.PrivateKey
	device  int64
	logs    *syncBuffer
	mu      sync.Mutex
	now     time.Time
	free    uint64
	dataDir string
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{t: t, logs: &syncBuffer{}, now: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC),
		free: 10 * margin, dataDir: t.TempDir()}
	db, _, err := database.Open(ctx, f.dataDir+"/acar.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// A Device to upload with, as the Pairing would leave it.
	err = db.QueryRowContext(ctx, `
		INSERT INTO accounts (username, username_key, password_hash, role, created_at, password_changed_at)
		VALUES ('alice', 'alice', 'x', 'admin', 0, 0) RETURNING id`).Scan(new(int64))
	if err != nil {
		t.Fatal(err)
	}
	err = db.QueryRowContext(ctx, `
		INSERT INTO devices (name, name_key, model, app_version, upload_token_hash, paired_at, paired_by)
		VALUES ('Léa', 'léa', '', '', x'00', 0, 1) RETURNING id`).Scan(&f.device)
	if err != nil {
		t.Fatal(err)
	}
	f.key, err = segments.KEM.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	f.store = f.open(db)
	return f
}

func (f *fixture) open(db *database.DB) *recordings.Service {
	f.t.Helper()
	logger := slog.New(slog.NewTextHandler(f.logs, nil))
	s, err := recordings.Open(context.Background(), db, f.dataDir, f.key, f.clock, f.freeSpace, logger)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *fixture) setFree(n uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.free = n
}

func (f *fixture) freeSpace(dir string) (uint64, error) {
	if !strings.HasPrefix(dir, f.dataDir) {
		f.t.Errorf("free space asked for %s, outside the data directory", dir)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.free, nil
}

var recording = segments.RecordingID{0x5f, 0x0c, 0x8a, 0x52, 0x3d, 0x6e, 0x4b, 0x1a, 0x9c, 0x27, 0x8e, 0x4f, 0x1d, 0x2b, 0x6a, 0x90}

// segment seals Segment number of the test Recording.
func (f *fixture) segment(number uint32, content string) []byte {
	f.t.Helper()
	h := segments.Header{Recording: recording, Number: number, CapturedAt: time.UnixMilli(1772355614250), Mode: segments.Video}
	return segmenttest.Seal(f.t, f.key.PublicKey().Bytes(), h, []byte(content))
}

func (f *fixture) receive(file []byte) (recordings.Receipt, bool, error) {
	f.t.Helper()
	return f.store.Receive(context.Background(), f.device, file)
}

func TestRefusesASegmentThatWouldLeaveLessThan100MBFree(t *testing.T) {
	f := newFixture(t)
	first, second := f.segment(0, "first"), f.segment(1, "second")

	f.setFree(margin + uint64(len(first)) - 1)
	if _, _, err := f.receive(first); !errors.Is(err, recordings.ErrStorageFull) {
		t.Errorf("one byte short of the margin: %v, want ErrStorageFull", err)
	}

	f.setFree(margin + uint64(len(first)))
	r, created, err := f.receive(first)
	if err != nil || !created {
		t.Fatalf("exactly the margin left after writing: %v, created %v; want it stored", err, created)
	}
	if r.SHA256 != sha256.Sum256(first) {
		t.Error("the Receipt does not carry the SHA-256 of the file sent")
	}

	// Once the disk is full, a Segment already kept still gets its Receipt.
	f.setFree(0)
	if again, created, err := f.receive(first); err != nil || created || again.SHA256 != r.SHA256 {
		t.Errorf("repeated Segment on a full disk: %v, created %v; want the same Receipt", err, created)
	}
	if _, _, err := f.receive(second); !errors.Is(err, recordings.ErrStorageFull) {
		t.Errorf("new Segment on a full disk: %v, want ErrStorageFull", err)
	}
}

func TestReceptionTimeIsThatOfTheFirstReception(t *testing.T) {
	f := newFixture(t)
	file := f.segment(3, "content")
	first, _, err := f.receive(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC); !first.ReceivedAt.Equal(want) {
		t.Errorf("ReceivedAt = %v, want %v", first.ReceivedAt, want)
	}

	f.advance(time.Hour)
	again, created, err := f.receive(file)

	if err != nil || created {
		t.Fatalf("repeated Segment: %v, created %v", err, created)
	}
	if !again.ReceivedAt.Equal(first.ReceivedAt) {
		t.Errorf("after a repeated upload ReceivedAt = %v, want the first reception %v", again.ReceivedAt, first.ReceivedAt)
	}
}

func TestFullDiskIsLoggedOnceUntilASegmentIsKeptAgain(t *testing.T) {
	f := newFixture(t)
	const line = `level=ERROR msg="disk almost full: segments are refused until space is freed"`

	f.setFree(0)
	for n := range uint32(3) {
		if _, _, err := f.receive(f.segment(n, "content")); !errors.Is(err, recordings.ErrStorageFull) {
			t.Fatalf("Segment %d on a full disk: %v", n, err)
		}
	}
	if got := strings.Count(f.logs.String(), line); got != 1 {
		t.Errorf("the full disk was logged %d times, want once:\n%s", got, f.logs)
	}

	f.setFree(10 * margin)
	if _, _, err := f.receive(f.segment(0, "content")); err != nil {
		t.Fatal(err)
	}
	f.setFree(0)
	f.receive(f.segment(1, "content"))
	if got := strings.Count(f.logs.String(), line); got != 2 {
		t.Errorf("full again after a Segment was kept: logged %d times in all, want twice", got)
	}
}
