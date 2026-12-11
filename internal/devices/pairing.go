package devices

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
)

const (
	// pairingTTL is how long a Pairing's QR code may be scanned.
	pairingTTL = 10 * time.Minute
	// tokenLen is the number of random bytes in a pairing token and in an
	// Upload token, both written in base64url without padding.
	tokenLen       = 32
	maxNameLen     = 64 // characters
	addressSetting = "pairing_address"
)

// InvalidError says which rule a Pairing's name or address broke. Its value
// is a code the web pages turn into a message.
type InvalidError string

const (
	ErrNameInvalid    InvalidError = "name_invalid"
	ErrNameTaken      InvalidError = "name_taken"
	ErrAddressInvalid InvalidError = "address_invalid"
)

func (e InvalidError) Error() string { return string(e) }

// Pairing is a Pairing just made by an Admin: what its QR code shows.
type Pairing struct {
	ID      int64
	Name    string
	URI     string // what the QR code holds (see PairingURI)
	Expires time.Time
}

// CreatePairing makes a Pairing for a phone to be called name, which will
// reach the server at address. The name, once trimmed, must be free among
// the Devices that may upload and the Pairings still waiting, whatever its
// case. The address becomes the one LastAddress proposes.
func (s *Service) CreatePairing(ctx context.Context, by auth.Account, name, address string) (Pairing, error) {
	name = strings.TrimSpace(name)
	if err := validateName(name); err != nil {
		return Pairing{}, err
	}
	address, err := normalizeAddress(address)
	if err != nil {
		return Pairing{}, err
	}
	token := newToken()
	now := s.now()
	p := Pairing{Name: name, URI: PairingURI(address, token, s.PublicKey()), Expires: now.Add(pairingTTL)}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Write first: a transaction that reads, then writes, can fail at
		// once instead of waiting when another one writes at the same time.
		if err := deleteExpiredPairings(ctx, tx, now); err != nil {
			return err
		}
		key := nameKey(name)
		// One statement checks the name is free and takes it, so two
		// Admins cannot both get it.
		err := tx.QueryRowContext(ctx, `
			INSERT INTO pairings (token_hash, name, name_key, created_by, created_at, expires_at)
			SELECT ?, ?, ?, ?, ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM devices WHERE name_key = ? AND revoked_at IS NULL)
			  AND NOT EXISTS (SELECT 1 FROM pairings WHERE name_key = ? AND device_id IS NULL)
			RETURNING id`,
			hashToken(token), name, key, by.ID, now.Unix(), p.Expires.Unix(), key, key).Scan(&p.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNameTaken
		} else if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO settings (name, value) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET value = excluded.value`, addressSetting, address)
		return err
	})
	if err != nil {
		return Pairing{}, err
	}
	s.logger.Info("pairing created", "device", name, "by", by.Username, "address", address)
	return p, nil
}

// LastAddress is the address of the latest Pairing, or "" if none was made.
func (s *Service) LastAddress(ctx context.Context) (string, error) {
	var address string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE name = ?", addressSetting).Scan(&address)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return address, err
}

// PurgePairings deletes the expired Pairings.
func (s *Service) PurgePairings(ctx context.Context) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return deleteExpiredPairings(ctx, tx, s.now()) })
}

func deleteExpiredPairings(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM pairings WHERE expires_at <= ?", now.Unix())
	return err
}

// validateName accepts 1 to 64 characters, none of them a control character.
func validateName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > maxNameLen || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, unicode.IsControl) {
		return ErrNameInvalid
	}
	return nil
}

// nameKey is the form of a Device name used to compare it, whatever its case.
func nameKey(name string) string { return strings.ToLower(name) }

// normalizeAddress accepts an http or https URL to the root of a server,
// with an optional port (ADR 0001), and returns it in lower-case scheme and
// host, without the trailing slash.
func normalizeAddress(address string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return "", ErrAddressInvalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", ErrAddressInvalid
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

func newToken() string {
	b := make([]byte, tokenLen)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashToken is what the database keeps of a pairing token or Upload token.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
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

var (
	// ErrPairingInvalid refuses a pairing request whose token is unknown,
	// expired, or already used with another Upload token: the phone can only
	// ask for a new QR code, so the three look alike.
	ErrPairingInvalid = errors.New("pairing token unknown, expired or used")
	// ErrRequestInvalid refuses a request the app should never have sent,
	// such as an Upload token of the wrong length.
	ErrRequestInvalid = errors.New("malformed request")
)

const maxDetailLen = 100 // characters in a Device's model or app version

// Pair turns the phone holding pairingToken into a Device, whose Upload token
// the phone drew itself. Repeating the same request before the Pairing
// expires changes nothing and returns the same Device, with created false, so
// a phone that lost the answer can ask again; unless the Device was revoked
// in the meantime.
func (s *Service) Pair(ctx context.Context, pairingToken, uploadToken, model, appVersion string) (d Device, created bool, err error) {
	if !isToken(uploadToken) || !validDetail(model) || !validDetail(appVersion) {
		s.logger.Warn("pairing refused: malformed request")
		return Device{}, false, ErrRequestInvalid
	}
	if !isToken(pairingToken) {
		s.logger.Warn("pairing refused: unknown or expired token")
		return Device{}, false, ErrPairingInvalid
	}
	uploadHash := hashToken(uploadToken)
	now := s.now()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var pairingID, createdBy int64
		var name, key string
		var deviceID sql.NullInt64
		var pairedHash []byte
		// A write that changes nothing, to read the Pairing with the
		// database locked for writing (see CreatePairing).
		err := tx.QueryRowContext(ctx, `
			UPDATE pairings SET expires_at = expires_at WHERE token_hash = ? AND expires_at > ?
			RETURNING id, name, name_key, created_by, device_id, upload_token_hash`,
			hashToken(pairingToken), now.Unix()).Scan(&pairingID, &name, &key, &createdBy, &deviceID, &pairedHash)
		if errors.Is(err, sql.ErrNoRows) {
			s.logger.Warn("pairing refused: unknown or expired token")
			return ErrPairingInvalid
		} else if err != nil {
			return err
		}

		if deviceID.Valid {
			if !bytes.Equal(pairedHash, uploadHash) {
				s.logger.Warn("pairing refused: token already used by another phone", "device", name)
				return ErrPairingInvalid
			}
			d, err = getDevice(ctx, tx, deviceID.Int64)
			if err == nil && d.Revoked() {
				s.logger.Warn("pairing refused: device revoked since", "device", name)
				return ErrPairingInvalid
			}
			return err
		}

		var taken bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM devices WHERE (name_key = ? AND revoked_at IS NULL) OR upload_token_hash = ?)`,
			key, uploadHash).Scan(&taken); err != nil {
			return err
		}
		if taken {
			s.logger.Warn("pairing refused: name or upload token already used by a device", "device", name)
			return ErrPairingInvalid
		}
		err = tx.QueryRowContext(ctx, `
			INSERT INTO devices (name, name_key, model, app_version, upload_token_hash, paired_at, paired_by)
			VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			name, key, model, appVersion, uploadHash, now.Unix(), createdBy).Scan(&deviceID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pairings SET device_id = ?, upload_token_hash = ? WHERE id = ?",
			deviceID, uploadHash, pairingID); err != nil {
			return err
		}
		created = true
		if d, err = getDevice(ctx, tx, deviceID.Int64); err != nil {
			return err
		}
		// In the name of the Admin who made the Pairing.
		_, err = audit.Record(ctx, tx, audit.Entry{At: now, Actor: audit.Account(createdBy, d.PairedBy),
			Action: audit.DevicePaired, Target: audit.Device(d.ID, d.Name)})
		return err
	})
	if err != nil {
		return Device{}, false, err
	}
	if created {
		s.logger.Info("device paired", "device", d.Name, "model", d.Model, "app_version", d.AppVersion, "by", d.PairedBy)
	} else {
		s.logger.Info("pairing repeated", "device", d.Name)
	}
	return d, created, nil
}

// isToken reports whether token can be a pairing token or an Upload token.
func isToken(token string) bool {
	b, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(b) == tokenLen
}

// validDetail accepts a model or app version as the app reports it: at most
// 100 characters, none of them a control character.
func validDetail(s string) bool {
	if utf8.RuneCountInString(s) > maxDetailLen || !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsControl)
}

// PairingState is how a Pairing is going, as the Admin's page shows it.
type PairingState string

const (
	PairingPending PairingState = "pending" // waiting for the phone to scan the QR code
	PairingDone    PairingState = "paired"  // the phone is now a Device
	PairingExpired PairingState = "expired" // the QR code can no longer be used
)

// StateOf returns how the Pairing id is going and, while it waits, how long
// is left. A Pairing deleted once expired, or that never was, is expired.
func (s *Service) StateOf(ctx context.Context, id int64) (PairingState, time.Duration, error) {
	var expires int64
	var paired bool
	err := s.db.QueryRowContext(ctx, "SELECT expires_at, device_id IS NOT NULL FROM pairings WHERE id = ?", id).
		Scan(&expires, &paired)
	switch left := time.Unix(expires, 0).Sub(s.now()); {
	case errors.Is(err, sql.ErrNoRows):
		return PairingExpired, 0, nil
	case err != nil:
		return "", 0, err
	case paired:
		return PairingDone, 0, nil
	case left <= 0:
		return PairingExpired, 0, nil
	default:
		return PairingPending, left, nil
	}
}
