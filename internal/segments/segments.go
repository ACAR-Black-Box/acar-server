// Package segments reads Segment files as the app writes them (docs/segment-format.md
// of acar-app): a header in clear, then the Segment's MP4 encrypted with HPKE
// for the server's key. The header is the HPKE info, so it is authenticated
// with the content: a Segment that opens has the header it claims.
package segments

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

const (
	// FormatVersion is the only version of the Segment format this server reads.
	FormatVersion = 1
	// HeaderSize is the size in bytes of the header of a FormatVersion Segment.
	HeaderSize = 34
	// minSize is the size of a FormatVersion Segment with an empty content:
	// its header, the encapsulated X25519 key and the AES-GCM tag.
	minSize = HeaderSize + 32 + 16
)

var magic = []byte("ACAR")

// The suite every Segment is sealed with (ADR 0002 of the app): base mode,
// DHKEM(X25519, HKDF-SHA256) / HKDF-SHA256 / AES-256-GCM, empty aad. KEM
// makes and reads the server's key.
var (
	KEM  = hpke.DHKEM(ecdh.X25519())
	kdf  = hpke.HKDFSHA256()
	aead = hpke.AES256GCM()
)

// Mode is what a Recording captures.
type Mode byte

const (
	Video Mode = 0
	Audio Mode = 1
)

func (m Mode) String() string {
	switch m {
	case Video:
		return "video"
	case Audio:
		return "audio"
	}
	return fmt.Sprintf("Mode(%d)", byte(m))
}

// RecordingID is the UUID the phone draws for a Recording.
type RecordingID [16]byte

// String writes id in the canonical form of a UUID, in lower case.
func (id RecordingID) String() string {
	h := hex.EncodeToString(id[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// ParseRecordingID reads a UUID in its canonical form, 8-4-4-4-12
// hexadecimal digits, in either case.
func ParseRecordingID(s string) (RecordingID, error) {
	var id RecordingID
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return id, fmt.Errorf("not a UUID: %q", s)
	}
	digits := s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	if _, err := hex.Decode(id[:], []byte(digits)); err != nil {
		return id, fmt.Errorf("not a UUID: %q", s)
	}
	return id, nil
}

// Header is the clear part of a Segment file.
type Header struct {
	Recording  RecordingID
	Number     uint32    // from 0
	CapturedAt time.Time // when its capture started, by the phone's clock, to the millisecond
	Mode       Mode
}

var (
	// ErrNotSegment refuses a file that is not a Segment at all: too short
	// for a header, an encapsulated key and a tag, without the magic, or with
	// an unknown mode.
	ErrNotSegment = errors.New("not a Segment file")
	// ErrUnsupportedFormat refuses a Segment in a format version this server
	// does not know, likely written by a newer app.
	ErrUnsupportedFormat = errors.New("unsupported Segment format version")
	// ErrUndecryptable refuses a Segment that does not open with the key:
	// sealed for another key, or altered since it was sealed.
	ErrUndecryptable = errors.New("Segment cannot be decrypted")
)

// readHeader decodes the header of a Segment file, without checking that the
// rest opens.
func readHeader(file []byte) (Header, error) {
	if len(file) < 5 || !bytes.Equal(file[:4], magic) {
		return Header{}, ErrNotSegment
	}
	if file[4] != FormatVersion {
		return Header{}, fmt.Errorf("%w %d", ErrUnsupportedFormat, file[4])
	}
	if len(file) < minSize {
		return Header{}, ErrNotSegment
	}
	var h Header
	copy(h.Recording[:], file[5:21])
	h.Number = binary.BigEndian.Uint32(file[21:25])
	h.CapturedAt = time.UnixMilli(int64(binary.BigEndian.Uint64(file[25:33])))
	h.Mode = Mode(file[33])
	if h.Mode != Video && h.Mode != Audio {
		return Header{}, fmt.Errorf("%w: unknown mode %d", ErrNotSegment, file[33])
	}
	return h, nil
}

// Open reads the header of a Segment file and decrypts its content with key.
func Open(file []byte, key hpke.PrivateKey) (Header, []byte, error) {
	h, err := readHeader(file)
	if err != nil {
		return Header{}, nil, err
	}
	content, err := hpke.Open(key, kdf, aead, file[:HeaderSize], file[HeaderSize:])
	if err != nil {
		return Header{}, nil, fmt.Errorf("%w: %v", ErrUndecryptable, err)
	}
	return h, content, nil
}
