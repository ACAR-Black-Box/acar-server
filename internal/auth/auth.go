// Package auth manages the web interface's Accounts and their Sessions: the
// Setup code that creates the first Admin, Invitations, roles (Admin or
// Reader), logins, password changes, Réinitialisations by an Admin, resets
// by the Operator and Closures, each written to the audit log in its
// transaction. Passwords are hashed with Argon2id, failures are
// throttled, and every decision that depends on the time asks the clock it
// was given.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/database"
)

const (
	// A Session ends after sessionIdle without a visit, or sessionMaxAge after
	// login, whichever comes first.
	sessionIdle   = 7 * 24 * time.Hour
	sessionMaxAge = 30 * 24 * time.Hour
	// lastSeenEvery spares a database write on every request: a Session's
	// last visit is only recorded when the previous record is this old.
	lastSeenEvery = time.Minute
	// hashWait is how long a password check waits for a free slot before
	// giving up with ErrBusy.
	hashWait = 5 * time.Second
	// setupThrottleKey throttles Setup code attempts, apart from usernames.
	setupThrottleKey = "\x00setup"
)

var (
	ErrSetupClosed    = errors.New("an account already exists: setup is closed")
	ErrWrongSetupCode = errors.New("wrong setup code")
	ErrBadCredentials = errors.New("wrong username or password")
	ErrWrongPassword  = errors.New("wrong current password")
	ErrNoSession      = errors.New("no valid session")
	ErrNoAccount      = errors.New("no such account")
	ErrBusy           = errors.New("too many password checks in progress, try again")
	// ErrNotAdmin refuses an action of an Account that is no longer an open Admin.
	ErrNotAdmin = errors.New("not an open admin")
)

// ThrottledError refuses an attempt made too soon after repeated failures.
type ThrottledError struct {
	RetryAfter time.Duration
}

func (e *ThrottledError) Error() string {
	return fmt.Sprintf("too many failed attempts: retry in %s", e.RetryAfter)
}

// Role is what an Account may do.
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleReader Role = "reader" // lists, plays and downloads Recordings, and manages nothing
)

// Account is an identity of the web interface.
type Account struct {
	ID                 int64
	Username           string
	Role               Role
	MustChangePassword bool
}

// Session is a new login: Token goes in the browser's cookie, which should
// not outlive Expires.
type Session struct {
	Token   string
	Expires time.Time
}

// Service is the entry point of the package.
type Service struct {
	db       *database.DB
	now      func() time.Time
	logger   *slog.Logger
	hasher   *hasher
	throttle *throttle

	mu        sync.Mutex
	setupCode string // normalized; empty when setup is closed
}

func New(db *database.DB, now func() time.Time, logger *slog.Logger) *Service {
	return &Service{
		db:       db,
		now:      now,
		logger:   logger,
		hasher:   newHasher(runtime.NumCPU(), hashWait),
		throttle: newThrottle(now),
	}
}

// OpenSetup makes a new Setup code and writes it to the logs if no account
// exists yet. The code lives in memory only: a restart makes a new one.
func (s *Service) OpenSetup(ctx context.Context) error {
	needed, err := s.NeedsSetup(ctx)
	if err != nil || !needed {
		return err
	}
	code := randomCode(3)
	s.mu.Lock()
	s.setupCode = normalizeCode(code)
	s.mu.Unlock()
	s.logger.Warn(fmt.Sprintf("Aucun compte. Ouvrez /setup sur ce serveur et saisissez le code %s.", code))
	return nil
}

// NeedsSetup reports whether no account exists yet.
func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM accounts)").Scan(&exists)
	return !exists, err
}

// Setup creates the first Admin, if code is the Setup code and no account
// exists yet, and logs them in.
func (s *Service) Setup(ctx context.Context, code, username, password, confirm string) (Account, Session, error) {
	s.mu.Lock()
	want := s.setupCode
	s.mu.Unlock()
	if want == "" {
		return Account{}, Session{}, ErrSetupClosed
	}
	if err := s.checkThrottle(setupThrottleKey, "setup"); err != nil {
		return Account{}, Session{}, err
	}
	if subtle.ConstantTimeCompare([]byte(normalizeCode(code)), []byte(want)) != 1 {
		s.throttle.failure(setupThrottleKey)
		s.logger.Warn("wrong setup code")
		return Account{}, Session{}, ErrWrongSetupCode
	}
	if err := validateUsername(username); err != nil {
		return Account{}, Session{}, err
	}
	if err := validatePassword(password, confirm); err != nil {
		return Account{}, Session{}, err
	}
	hash, err := s.hasher.hash(ctx, password)
	if err != nil {
		return Account{}, Session{}, err
	}

	acc := Account{Username: username, Role: RoleAdmin}
	var sess Session
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		// One statement checks that no account exists and creates this one,
		// so two simultaneous setups cannot both succeed.
		res, err := tx.ExecContext(ctx, `
			INSERT INTO accounts (username, username_key, password_hash, role, created_at, password_changed_at)
			SELECT ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM accounts)`,
			username, usernameKey(username), hash, RoleAdmin, now, now)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrSetupClosed
		}
		if acc.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := s.record(ctx, tx, audit.Setup, audit.FirstAdmin, audit.AccountTarget(acc.ID, acc.Username), nil); err != nil {
			return err
		}
		sess, err = s.newSession(ctx, tx, acc.ID)
		return err
	})
	if err != nil {
		return Account{}, Session{}, err
	}
	s.mu.Lock()
	s.setupCode = ""
	s.mu.Unlock()
	s.throttle.success(setupThrottleKey)
	s.logger.Info("first admin created", "username", acc.Username)
	return acc, sess, nil
}

// Login checks a username, whatever its case, and its password, and opens a
// Session. A wrong username and a wrong password give the same error.
func (s *Service) Login(ctx context.Context, username, password string) (Account, Session, error) {
	key := usernameKey(username)
	if err := s.checkThrottle(key, username); err != nil {
		return Account{}, Session{}, err
	}
	acc, hash, err := s.findAccount(ctx, key)
	if err != nil && !errors.Is(err, ErrNoAccount) {
		return Account{}, Session{}, err
	}
	match, stale, err := s.hasher.verify(ctx, hash, password) // a dummy hash when there is no account
	if err != nil {
		return Account{}, Session{}, err
	}
	if !match {
		if validateUsername(username) == nil {
			s.throttle.failure(key)
		} else {
			// No account can have this name: counting its failures would
			// only let a flood of long names fill the throttle's memory.
			username = truncate(username, maxUsernameLen)
		}
		s.logger.Warn("login failed", "username", username)
		return Account{}, Session{}, ErrBadCredentials
	}
	s.throttle.success(key)
	if stale {
		s.rehash(ctx, acc, password)
	}
	var sess Session
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		sess, err = s.newSession(ctx, tx, acc.ID)
		return err
	}); err != nil {
		return Account{}, Session{}, err
	}
	s.logger.Info("login succeeded", "username", acc.Username)
	return acc, sess, nil
}

// rehash replaces a password hash made with older parameters. A failure only
// postpones it to the next login.
func (s *Service) rehash(ctx context.Context, acc Account, password string) {
	hash, err := s.hasher.hash(ctx, password)
	if err == nil {
		_, err = s.db.ExecContext(ctx, "UPDATE accounts SET password_hash = ? WHERE id = ?", hash, acc.ID)
	}
	if err != nil {
		s.logger.Error("rehashing password", "username", acc.Username, "err", err)
		return
	}
	s.logger.Info("password rehashed with current parameters", "username", acc.Username)
}

// Authenticate returns the Account whose Session token is, or ErrNoSession if
// the token is unknown or its Session has expired (it is then deleted).
func (s *Service) Authenticate(ctx context.Context, token string) (Account, error) {
	tokenHash, ok := hashToken(token)
	if !ok {
		return Account{}, ErrNoSession
	}
	var acc Account
	var created, lastSeen int64
	err := s.db.QueryRowContext(ctx, `
		SELECT a.id, a.username, a.role, a.must_change_password, s.created_at, s.last_seen_at
		FROM sessions s JOIN accounts a ON a.id = s.account_id
		WHERE s.token_hash = ? AND a.closed_at IS NULL`, tokenHash).
		Scan(&acc.ID, &acc.Username, &acc.Role, &acc.MustChangePassword, &created, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNoSession
	} else if err != nil {
		return Account{}, err
	}

	now := s.now()
	if expired(now, time.Unix(created, 0), time.Unix(lastSeen, 0)) {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash); err != nil {
			return Account{}, err
		}
		return Account{}, ErrNoSession
	}
	if now.Sub(time.Unix(lastSeen, 0)) >= lastSeenEvery {
		if _, err := s.db.ExecContext(ctx,
			"UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?", now.Unix(), tokenHash); err != nil {
			return Account{}, err
		}
	}
	return acc, nil
}

// Logout ends the Session of token, which belongs to acc.
func (s *Service) Logout(ctx context.Context, acc Account, token string) error {
	tokenHash, _ := hashToken(token)
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash); err != nil {
		return err
	}
	s.logger.Info("logout", "username", acc.Username)
	return nil
}

// ChangePassword replaces acc's password, given the current one, and ends
// every Session of acc but the one of token.
func (s *Service) ChangePassword(ctx context.Context, acc Account, token, current, password, confirm string) error {
	if err := validatePassword(password, confirm); err != nil {
		return err
	}
	key := usernameKey(acc.Username)
	if err := s.checkThrottle(key, acc.Username); err != nil {
		return err
	}
	_, hash, err := s.findAccount(ctx, key)
	if err != nil {
		return err
	}
	match, _, err := s.hasher.verify(ctx, hash, current)
	if err != nil {
		return err
	}
	if !match {
		s.throttle.failure(key)
		s.logger.Warn("password change refused: wrong current password", "username", acc.Username)
		return ErrWrongPassword
	}
	s.throttle.success(key)
	newHash, err := s.hasher.hash(ctx, password)
	if err != nil {
		return err
	}
	tokenHash, _ := hashToken(token)
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE accounts SET password_hash = ?, must_change_password = 0, password_changed_at = ?
			WHERE id = ?`, newHash, s.now().Unix(), acc.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			"DELETE FROM sessions WHERE account_id = ? AND token_hash <> ?", acc.ID, tokenHash)
		return err
	})
	if err != nil {
		return err
	}
	s.logger.Info("password changed", "username", acc.Username)
	return nil
}

// ResetPassword gives the open account named username, whatever its case, a
// generated temporary password to change at its next login, ends all its
// Sessions and cancels its Réinitialisation waiting, if any. It returns the temporary password and the account's username.
func (s *Service) ResetPassword(ctx context.Context, username string) (password, name string, err error) {
	password = randomCode(4)
	hash, err := s.hasher.hash(ctx, password)
	if err != nil {
		return "", "", err
	}
	var id int64
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Write first: a transaction that reads, then writes, can fail at
		// once instead of waiting when the server writes at the same time.
		err := tx.QueryRowContext(ctx, `
			UPDATE accounts SET password_hash = ?, must_change_password = 1, password_changed_at = ?
			WHERE username_key = ? AND closed_at IS NULL RETURNING id, username`, hash, s.now().Unix(), usernameKey(username)).
			Scan(&id, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoAccount
		} else if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ?", id); err != nil {
			return err
		}
		// One way in at a time: a Réinitialisation waiting no longer serves.
		if err := s.cancelResets(ctx, tx, audit.Operator, "account_id = ?", id); err != nil {
			return err
		}
		return s.record(ctx, tx, audit.Operator, audit.OperatorReset, audit.AccountTarget(id, name), nil)
	})
	if err != nil {
		return "", "", err
	}
	s.logger.Info("password reset", "username", name)
	return password, name, nil
}

// PurgeSessions deletes the expired Sessions.
func (s *Service) PurgeSessions(ctx context.Context) error {
	now := s.now()
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE last_seen_at <= ? OR created_at <= ?",
		now.Add(-sessionIdle).Unix(), now.Add(-sessionMaxAge).Unix())
	return err
}

// checkThrottle refuses an attempt on key made too soon after repeated failures.
func (s *Service) checkThrottle(key, username string) error {
	wait := s.throttle.wait(key)
	if wait == 0 {
		return nil
	}
	if key == setupThrottleKey {
		s.logger.Warn("setup attempt throttled", "retry_after", wait)
	} else {
		s.logger.Warn("login attempt throttled", "username", username, "retry_after", wait)
	}
	return &ThrottledError{RetryAfter: wait}
}

func (s *Service) findAccount(ctx context.Context, key string) (acc Account, passwordHash string, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT id, username, role, must_change_password, password_hash FROM accounts WHERE username_key = ? AND closed_at IS NULL`, key).
		Scan(&acc.ID, &acc.Username, &acc.Role, &acc.MustChangePassword, &passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, "", ErrNoAccount
	}
	return acc, passwordHash, err
}

func (s *Service) newSession(ctx context.Context, tx *sql.Tx, accountID int64) (Session, error) {
	token := base64.RawURLEncoding.EncodeToString(randomBytes(tokenLen))
	tokenHash, _ := hashToken(token)
	now := s.now()
	_, err := tx.ExecContext(ctx,
		"INSERT INTO sessions (token_hash, account_id, created_at, last_seen_at) VALUES (?, ?, ?, ?)",
		tokenHash, accountID, now.Unix(), now.Unix())
	return Session{Token: token, Expires: now.Add(sessionMaxAge)}, err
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

const tokenLen = 32 // random bytes in a Session token

// hashToken returns what the database keeps of a Session token. ok is false
// if token cannot be one, which spares a lookup.
func hashToken(token string) (hash []byte, ok bool) {
	if base64.RawURLEncoding.DecodedLen(len(token)) != tokenLen {
		return nil, false
	}
	sum := sha256.Sum256([]byte(token))
	return sum[:], true
}

func expired(now, created, lastSeen time.Time) bool {
	return !now.Before(lastSeen.Add(sessionIdle)) || !now.Before(created.Add(sessionMaxAge))
}

// truncate cuts s to at most n bytes, for logging a value of any length.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// IsAdmin reports whether the account holds the Admin role.
func (a Account) IsAdmin() bool { return a.Role == RoleAdmin }
