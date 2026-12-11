// Package devices manages the phones that may upload Segments: the server's
// encryption key, the Pairing that turns a phone into a Device, the Device's
// Upload token and its Revocation. Every decision that depends on the time
// asks the clock it was given.
package devices

import (
	"context"
	"crypto/hpke"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/database"
)

// Service is the entry point of the package.
type Service struct {
	db     *database.DB
	now    func() time.Time
	logger *slog.Logger
	key    hpke.PrivateKey
}

// Open readies the server's encryption key, making it on the first start,
// and logs its fingerprint.
func Open(ctx context.Context, db *database.DB, now func() time.Time, logger *slog.Logger) (*Service, error) {
	key, created, err := loadOrCreateKey(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("loading the server key: %w", err)
	}
	s := &Service{db: db, now: now, logger: logger, key: key}
	if created {
		logger.Info("server key generated")
	}
	logger.Info("server key", "fingerprint", s.Fingerprint())
	return s, nil
}

// PublicKey is the key Devices encrypt their Segments for.
func (s *Service) PublicKey() []byte { return s.key.PublicKey().Bytes() }

// PrivateKey opens the Segments Devices send. It is the server's only key
// (ADR 0003).
func (s *Service) PrivateKey() hpke.PrivateKey { return s.key }

// Fingerprint identifies the server's public key, for people to compare.
func (s *Service) Fingerprint() string { return fingerprint(s.PublicKey()) }

// Device is a paired phone, as the server knows it.
type Device struct {
	ID         int64
	Name       string
	Model      string
	AppVersion string
	PairedAt   time.Time
	PairedBy   string    // username of the Admin who made the Pairing
	LastSeen   time.Time // last request that passed authentication; zero if none yet
	RevokedAt  time.Time // zero while the Device may upload
	RevokedBy  string
}

// Revoked reports whether the Device's Revocation took place.
func (d Device) Revoked() bool { return !d.RevokedAt.IsZero() }

const selectDevices = `
	SELECT d.id, d.name, d.model, d.app_version, d.paired_at, p.username,
	       COALESCE(d.last_seen_at, 0), COALESCE(d.revoked_at, 0), COALESCE(r.username, '')
	FROM devices d
	JOIN accounts p ON p.id = d.paired_by
	LEFT JOIN accounts r ON r.id = d.revoked_by`

// List returns every Device: those that may upload first, by name, then the
// revoked ones, the latest Revocation first.
func (s *Service) List(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, selectDevices+`
		ORDER BY d.revoked_at IS NOT NULL, d.revoked_at DESC, d.name_key, d.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func getDevice(ctx context.Context, tx *sql.Tx, id int64) (Device, error) {
	return scanDevice(tx.QueryRowContext(ctx, selectDevices+" WHERE d.id = ?", id))
}

func scanDevice(row interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var paired, lastSeen, revoked int64
	err := row.Scan(&d.ID, &d.Name, &d.Model, &d.AppVersion, &paired, &d.PairedBy, &lastSeen, &revoked, &d.RevokedBy)
	d.PairedAt = time.Unix(paired, 0)
	if lastSeen != 0 {
		d.LastSeen = time.Unix(lastSeen, 0)
	}
	if revoked != 0 {
		d.RevokedAt = time.Unix(revoked, 0)
	}
	return d, err
}

var (
	ErrUnknownDevice = errors.New("unknown upload token")
	ErrDeviceRevoked = errors.New("device revoked")
)

// Authenticate returns the Device whose Upload token is uploadToken, if it may
// still upload: ErrUnknownDevice if no Device has it, ErrDeviceRevoked after
// its Revocation, which thus applies from the Device's next request. A Device
// let in is seen now, whatever becomes of its request.
func (s *Service) Authenticate(ctx context.Context, uploadToken string) (Device, error) {
	if !isToken(uploadToken) {
		s.logger.Warn("upload token refused: unknown")
		return Device{}, ErrUnknownDevice
	}
	d, err := scanDevice(s.db.QueryRowContext(ctx, selectDevices+" WHERE d.upload_token_hash = ?", hashToken(uploadToken)))
	if errors.Is(err, sql.ErrNoRows) {
		s.logger.Warn("upload token refused: unknown")
		return Device{}, ErrUnknownDevice
	} else if err != nil {
		return Device{}, err
	}
	if d.Revoked() {
		s.logger.Warn("upload token refused: device revoked", "device", d.Name)
		return Device{}, ErrDeviceRevoked
	}
	d.LastSeen = time.Unix(s.now().Unix(), 0)
	if _, err := s.db.ExecContext(ctx, "UPDATE devices SET last_seen_at = ? WHERE id = ?", d.LastSeen.Unix(), d.ID); err != nil {
		return Device{}, err
	}
	return d, nil
}

// ErrNoDevice says no Device has the id asked for.
var ErrNoDevice = errors.New("no such device")

// Get returns the Device id.
func (s *Service) Get(ctx context.Context, id int64) (Device, error) {
	d, err := scanDevice(s.db.QueryRowContext(ctx, selectDevices+" WHERE d.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNoDevice
	}
	return d, err
}

// Revoke ends for good the right of the Device id to upload, from its next
// request on. Revoking a revoked Device changes nothing.
func (s *Service) Revoke(ctx context.Context, by auth.Account, id int64) error {
	var name string
	now := s.now()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `
			UPDATE devices SET revoked_at = ?, revoked_by = ? WHERE id = ? AND revoked_at IS NULL RETURNING name`,
			now.Unix(), by.ID, id).Scan(&name); err != nil {
			return err
		}
		_, err := audit.Record(ctx, tx, audit.Entry{At: now, Actor: audit.Account(by.ID, by.Username),
			Action: audit.DeviceRevoked, Target: audit.Device(id, name)})
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.Get(ctx, id) // already revoked, or unknown
		return err
	} else if err != nil {
		return err
	}
	s.logger.Info("device revoked", "device", name, "by", by.Username)
	return nil
}
