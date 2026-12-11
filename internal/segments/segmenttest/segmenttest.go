// Package segmenttest seals Segments in tests as the app does
// (docs/segment-format.md of acar-app). It writes the header byte by byte on
// its own, so that a mistake in the server's reader cannot hide behind the
// same mistake here; the app's own fixture in ../testdata checks both against
// the app.
package segmenttest

import (
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/binary"
	"testing"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// Header encodes h as a version 1 Segment header.
func Header(h segments.Header) []byte {
	b := make([]byte, 0, 34)
	b = append(b, "ACAR"...)
	b = append(b, 1)
	b = append(b, h.Recording[:]...)
	b = binary.BigEndian.AppendUint32(b, h.Number)
	b = binary.BigEndian.AppendUint64(b, uint64(h.CapturedAt.UnixMilli()))
	return append(b, byte(h.Mode))
}

// Seal returns the Segment file for content under h, sealed for publicKey,
// the server's 32-byte X25519 public key, with the app's suite: DHKEM(X25519,
// HKDF-SHA256) / HKDF-SHA256 / AES-256-GCM.
func Seal(t testing.TB, publicKey []byte, h segments.Header, content []byte) []byte {
	t.Helper()
	pk, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	header := Header(h)
	sealed, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), header, content)
	if err != nil {
		t.Fatal(err)
	}
	return append(header, sealed...)
}
