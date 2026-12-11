package devices

import (
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/acar-black-box/acar-server/internal/database"
	"github.com/acar-black-box/acar-server/internal/segments"
)

// privateKeySetting names the server key's row in the settings table.
const privateKeySetting = "hpke_private_key"

// kem is the key encapsulation of the suite every Device encrypts its
// Segments with (ADR 0002 of the app): DHKEM X25519 / HKDF-SHA256 / AES-256-GCM.
var kem = segments.KEM

// loadOrCreateKey reads the server's HPKE private key from the database, or
// makes one and stores it there if there is none yet (ADR 0003). created
// says which.
func loadOrCreateKey(ctx context.Context, db *database.DB) (key hpke.PrivateKey, created bool, err error) {
	fresh, err := kem.GenerateKey()
	if err != nil {
		return nil, false, err
	}
	freshBytes, err := fresh.Bytes()
	if err != nil {
		return nil, false, err
	}
	// Insert the fresh key unless one exists, then read whichever is stored:
	// two processes starting together still end up with the same key.
	res, err := db.ExecContext(ctx,
		"INSERT INTO settings (name, value) VALUES (?, ?) ON CONFLICT (name) DO NOTHING", privateKeySetting, freshBytes)
	if err != nil {
		return nil, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	var stored []byte
	if err := db.QueryRowContext(ctx, "SELECT value FROM settings WHERE name = ?", privateKeySetting).Scan(&stored); err != nil {
		return nil, false, err
	}
	key, err = kem.NewPrivateKey(stored)
	if err != nil {
		return nil, false, err
	}
	return key, n == 1, nil
}

// fingerprint is the start of the SHA-256 of a public key, in groups of four
// hexadecimal digits, short enough to compare by eye.
func fingerprint(publicKey []byte) string {
	sum := sha256.Sum256(publicKey)
	digits := hex.EncodeToString(sum[:16])
	groups := make([]string, 0, len(digits)/4)
	for i := 0; i < len(digits); i += 4 {
		groups = append(groups, digits[i:i+4])
	}
	return strings.Join(groups, " ")
}
