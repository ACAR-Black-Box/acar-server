package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// argonParams are the settings of one Argon2id hash.
type argonParams struct {
	memory  uint32 // KiB
	time    uint32
	threads uint8
	saltLen int
	keyLen  int
}

// currentParams are OWASP's minimum recommendation for Argon2id. Raising them
// in a later version is enough: each password is rehashed at its next login.
var currentParams = argonParams{memory: 19 * 1024, time: 2, threads: 1, saltLen: 16, keyLen: 32}

var b64 = base64.RawStdEncoding

// hasher computes Argon2id hashes, a bounded number at a time: each one takes
// 19 MiB and a CPU core for tens of milliseconds, so a flood of login
// attempts queues here instead of exhausting a small machine.
type hasher struct {
	slots   chan struct{}
	maxWait time.Duration
	dummy   string // a hash checked when the username is unknown, so the answer takes as long
}

func newHasher(concurrency int, maxWait time.Duration) *hasher {
	h := &hasher{slots: make(chan struct{}, concurrency), maxWait: maxWait}
	h.dummy = encodeHash(randomBytes(16), currentParams)
	return h
}

func (h *hasher) acquire(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, h.maxWait)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ErrBusy
	}
}

func (h *hasher) release() { <-h.slots }

// hash returns password's hash with the current parameters, in PHC string format.
func (h *hasher) hash(ctx context.Context, password string) (string, error) {
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()
	return encodeHash([]byte(password), currentParams), nil
}

// verify reports whether password matches encoded, and whether encoded was
// made with other parameters than the current ones and should be replaced.
// An empty encoded is checked against a dummy hash and never matches.
func (h *hasher) verify(ctx context.Context, encoded, password string) (match, stale bool, err error) {
	known := encoded != ""
	if !known {
		encoded = h.dummy
	}
	p, salt, key, err := decodeHash(encoded)
	if err != nil {
		return false, false, err
	}
	if err := h.acquire(ctx); err != nil {
		return false, false, err
	}
	defer h.release()
	got := argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, uint32(len(key)))
	match = subtle.ConstantTimeCompare(got, key) == 1 && known
	return match, p != currentParams, nil
}

func encodeHash(password []byte, p argonParams) string {
	salt := randomBytes(p.saltLen)
	key := argon2.IDKey(password, salt, p.time, p.memory, p.threads, uint32(p.keyLen))
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.memory, p.time, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

func decodeHash(encoded string) (p argonParams, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return p, nil, nil, errors.New("password hash is not in argon2id PHC format")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.time, &p.threads); err != nil {
		return p, nil, nil, fmt.Errorf("password hash parameters: %w", err)
	}
	if salt, err = b64.DecodeString(parts[4]); err != nil {
		return p, nil, nil, fmt.Errorf("password hash salt: %w", err)
	}
	if key, err = b64.DecodeString(parts[5]); err != nil {
		return p, nil, nil, fmt.Errorf("password hash: %w", err)
	}
	p.saltLen, p.keyLen = len(salt), len(key)
	return p, salt, key, nil
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b) // never fails: crypto/rand.Read panics rather than return an error
	return b
}
