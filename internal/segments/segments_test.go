package segments_test

import (
	"bytes"
	"crypto/hpke"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// The fixture is a Segment the app's own code sealed with its development
// key: see testdata/README.md for where it comes from and how to remake it.
func appFixture(t *testing.T) (file, content []byte, key hpke.PrivateKey) {
	t.Helper()
	file, err := os.ReadFile("testdata/app-segment.bin")
	if err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile("testdata/app-segment.mp4")
	if err != nil {
		t.Fatal(err)
	}
	keyHex, err := os.ReadFile("testdata/development-private-key.hex")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(strings.TrimSpace(string(keyHex)))
	if err != nil {
		t.Fatal(err)
	}
	key, err = segments.KEM.NewPrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return file, content, key
}

func TestOpensASegmentSealedByTheApp(t *testing.T) {
	file, content, key := appFixture(t)

	h, clear, err := segments.Open(file, key)

	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := h.Recording.String(); got != "5f0c8a52-3d6e-4b1a-9c27-8e4f1d2b6a90" {
		t.Errorf("Recording = %s", got)
	}
	if h.Number != 7 {
		t.Errorf("Number = %d, want 7", h.Number)
	}
	if want := time.UnixMilli(1772355614250); !h.CapturedAt.Equal(want) {
		t.Errorf("CapturedAt = %v, want %v", h.CapturedAt, want)
	}
	if h.Mode != segments.Video {
		t.Errorf("Mode = %v, want Video", h.Mode)
	}
	if !bytes.Equal(clear, content) {
		t.Error("the clear content is not the MP4 the app sealed")
	}
}

func TestRefusesWhatItCannotOpenWithDistinctErrors(t *testing.T) {
	file, _, key := appFixture(t)
	with := func(at int, b byte) []byte {
		f := bytes.Clone(file)
		f[at] = b
		return f
	}
	otherKey, err := segments.KEM.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		file []byte
		key  hpke.PrivateKey
		want error
	}{
		{"empty", nil, key, segments.ErrNotSegment},
		{"shorter than a header", file[:33], key, segments.ErrNotSegment},
		{"no magic", with(0, 'B'), key, segments.ErrNotSegment},
		{"unknown mode", with(33, 2), key, segments.ErrNotSegment},
		{"newer format version", with(4, 2), key, segments.ErrUnsupportedFormat},
		{"header altered after sealing", with(24, 8), key, segments.ErrUndecryptable},
		{"content altered", with(len(file)-1, file[len(file)-1]^1), key, segments.ErrUndecryptable},
		{"header only", file[:segments.HeaderSize], key, segments.ErrNotSegment},
		{"no room for a key and a tag", file[:segments.HeaderSize+47], key, segments.ErrNotSegment},
		{"content cut short", file[:segments.HeaderSize+48], key, segments.ErrUndecryptable},
		{"sealed for another key", file, otherKey, segments.ErrUndecryptable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := segments.Open(tc.file, tc.key); !errors.Is(err, tc.want) {
				t.Errorf("Open = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRecordingIDsAreReadInTheirCanonicalForm(t *testing.T) {
	id, err := segments.ParseRecordingID("5F0C8A52-3D6E-4B1A-9C27-8E4F1D2B6A90")
	if err != nil || id.String() != "5f0c8a52-3d6e-4b1a-9c27-8e4f1d2b6a90" {
		t.Errorf("ParseRecordingID = %v, %v", id, err)
	}
	for _, bad := range []string{"", "5f0c8a52", "5f0c8a523d6e4b1a9c278e4f1d2b6a90", "5f0c8a52-3d6e-4b1a-9c27-8e4f1d2b6a9g",
		"{5f0c8a52-3d6e-4b1a-9c27-8e4f1d2b6a90}", "5f0c8a52-3d6e-4b1a-9c278-e4f1d2b6a90"} {
		if _, err := segments.ParseRecordingID(bad); err == nil {
			t.Errorf("ParseRecordingID(%q) accepted", bad)
		}
	}
}
