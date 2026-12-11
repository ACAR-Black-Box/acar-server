package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
)

const (
	// ErrSelf refuses an Admin's change of their own role, and the Closure
	// or Réinitialisation of their own Account.
	ErrSelf InvalidError = "self"
	// ErrLastAdmin refuses to demote or close the last open Admin.
	ErrLastAdmin InvalidError = "last_admin"
)

// accountRow is an Account locked for writing in a transaction.
type accountRow struct {
	username string
	role     Role
	closed   bool
}

// lockAccount reads the Account id with a write that changes nothing, so
// that the database is locked for writing until the transaction ends: two
// Admins acting at once then see each other's changes.
func lockAccount(ctx context.Context, tx *sql.Tx, id int64) (accountRow, error) {
	var a accountRow
	err := tx.QueryRowContext(ctx, "UPDATE accounts SET role = role WHERE id = ? RETURNING username, role, closed_at IS NOT NULL", id).
		Scan(&a.username, &a.role, &a.closed)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNoAccount
	}
	return a, err
}

// checkAdmin refuses an action of by if it is no longer an open Admin.
func checkAdmin(ctx context.Context, tx *sql.Tx, by Account) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND closed_at IS NULL)",
		by.ID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotAdmin
	}
	return nil
}

// otherAdmins counts the open Admins but id.
func otherAdmins(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM accounts WHERE role = 'admin' AND closed_at IS NULL AND id <> ?", id).Scan(&n)
	return n, err
}

// beginAction locks the Account id that the open Admin by acts on, and
// checks it may: not by itself, and only while open.
func beginAction(ctx context.Context, tx *sql.Tx, by Account, id int64) (accountRow, error) {
	if id == by.ID {
		return accountRow{}, ErrSelf
	}
	target, err := lockAccount(ctx, tx, id)
	if err != nil {
		return accountRow{}, err
	}
	if target.closed {
		return accountRow{}, ErrNoAccount
	}
	return target, checkAdmin(ctx, tx, by)
}

// ChangeRole gives the Account id role, from its next request on. An Admin
// demoted no longer vouches for the Invitations and Réinitialisations they
// made: those waiting are cancelled.
func (s *Service) ChangeRole(ctx context.Context, by Account, id int64, role Role) error {
	if !validRole(role) {
		return ErrRoleInvalid
	}
	var name string
	var old Role
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		target, err := beginAction(ctx, tx, by, id)
		if err != nil {
			return err
		}
		name, old = target.username, target.role
		if old == role {
			return nil
		}
		if old == RoleAdmin {
			if n, err := otherAdmins(ctx, tx, id); err != nil {
				return err
			} else if n == 0 {
				return ErrLastAdmin
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE accounts SET role = ? WHERE id = ?", role, id); err != nil {
			return err
		}
		if err := s.record(ctx, tx, audit.Account(by.ID, by.Username), audit.RoleChanged, audit.AccountTarget(id, name),
			map[string]string{"from": string(old), "to": string(role)}); err != nil {
			return err
		}
		if old == RoleAdmin {
			return s.cancelLinksOf(ctx, tx, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if old != role {
		s.logger.Info("role changed", "username", name, "from", old, "to", role, "by", by.Username)
	}
	return nil
}

// cancelLinksOf cancels the Invitations and Réinitialisations that the
// Account id made and that were not used, expired ones included (an
// Invitation can be renewed), in the name of the server.
func (s *Service) cancelLinksOf(ctx context.Context, tx *sql.Tx, id int64) error {
	now := s.now().Unix()
	rows, err := tx.QueryContext(ctx, `
		UPDATE invitations SET cancelled_at = ?
		WHERE created_by = ? AND accepted_at IS NULL AND cancelled_at IS NULL
		RETURNING id, role, mention`, now, id)
	if err != nil {
		return err
	}
	var cancelled []audit.Target
	for rows.Next() {
		var invID int64
		var role, mention string
		if err := rows.Scan(&invID, &role, &mention); err != nil {
			rows.Close()
			return err
		}
		cancelled = append(cancelled, audit.Invitation(invID, role, mention))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range cancelled {
		if err := s.record(ctx, tx, audit.Server, audit.InvitationCancelled, t, nil); err != nil {
			return err
		}
	}
	return s.cancelResets(ctx, tx, audit.Server, "created_by = ?", id)
}

// cancelResets cancels the Réinitialisations not used, expired or not, that
// where chooses, in the name of actor.
func (s *Service) cancelResets(ctx context.Context, tx *sql.Tx, actor audit.Actor, where string, args ...any) error {
	now := s.now().Unix()
	var by any
	if actor.Kind == audit.ByAccount {
		by = actor.AccountID
	}
	rows, err := tx.QueryContext(ctx, `
		UPDATE password_resets SET cancelled_at = ?, cancelled_by = ?
		WHERE used_at IS NULL AND cancelled_at IS NULL AND `+where+`
		RETURNING account_id, (SELECT username FROM accounts WHERE id = password_resets.account_id)`,
		append([]any{now, by}, args...)...)
	if err != nil {
		return err
	}
	var cancelled []audit.Target
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		cancelled = append(cancelled, audit.AccountTarget(id, name))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range cancelled {
		if err := s.record(ctx, tx, actor, audit.ResetCancelled, t, nil); err != nil {
			return err
		}
	}
	return nil
}

// CreateReset makes a Réinitialisation of the Account id: its password stops
// working and its Sessions end at once, and its link lets its holder choose
// a new one. It replaces any Réinitialisation of the Account still waiting.
func (s *Service) CreateReset(ctx context.Context, by Account, id int64) (Link, error) {
	token, hash := newLinkToken()
	now := s.now()
	l := Link{Token: token, Expires: now.Add(linkTTL)}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		target, err := beginAction(ctx, tx, by, id)
		if err != nil {
			return err
		}
		l.Account = target.username
		// The new one replaces it: cancelled by the Admin who makes it.
		if err := s.cancelResets(ctx, tx, audit.Account(by.ID, by.Username), "account_id = ?", id); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO password_resets (token_hash, account_id, created_by, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?) RETURNING id`, hash, id, by.ID, now.Unix(), l.Expires.Unix()).Scan(&l.ID); err != nil {
			return err
		}
		// An empty hash never matches: a login fails as with a wrong password.
		if _, err := tx.ExecContext(ctx, "UPDATE accounts SET password_hash = '' WHERE id = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ?", id); err != nil {
			return err
		}
		return s.record(ctx, tx, audit.Account(by.ID, by.Username), audit.ResetCreated, audit.AccountTarget(id, target.username), nil)
	})
	if err != nil {
		return Link{}, err
	}
	s.logger.Info("password reset link created", "username", l.Account, "by", by.Username)
	return l, nil
}

// ResetFor returns the username of the Account whose Réinitialisation link
// holds token, if it can still be used.
func (s *Service) ResetFor(ctx context.Context, token string) (string, error) {
	hash, ok := hashToken(token)
	if !ok {
		return "", ErrLinkInvalid
	}
	var name string
	err := s.db.QueryRowContext(ctx, `
		SELECT a.username FROM password_resets r JOIN accounts a ON a.id = r.account_id
		WHERE r.token_hash = ? AND r.used_at IS NULL AND r.cancelled_at IS NULL AND r.expires_at > ? AND a.closed_at IS NULL`,
		hash, s.now().Unix()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrLinkInvalid
	}
	return name, err
}

// UseReset gives the Account of the Réinitialisation whose link holds token
// a new password, lifts any obligation to change it, and logs it in.
func (s *Service) UseReset(ctx context.Context, token, password, confirm string) (Account, Session, error) {
	hash, ok := hashToken(token)
	if !ok {
		return Account{}, Session{}, ErrLinkInvalid
	}
	if _, err := s.ResetFor(ctx, token); err != nil {
		return Account{}, Session{}, err
	}
	if err := validatePassword(password, confirm); err != nil {
		return Account{}, Session{}, err
	}
	passwordHash, err := s.hasher.hash(ctx, password)
	if err != nil {
		return Account{}, Session{}, err
	}
	var acc Account
	var sess Session
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		err := tx.QueryRowContext(ctx, `
			UPDATE password_resets SET used_at = ?
			WHERE token_hash = ? AND used_at IS NULL AND cancelled_at IS NULL AND expires_at > ?
			  AND EXISTS (SELECT 1 FROM accounts WHERE id = password_resets.account_id AND closed_at IS NULL)
			RETURNING account_id`, now, hash, now).Scan(&acc.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLinkInvalid
		} else if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
			UPDATE accounts SET password_hash = ?, must_change_password = 0, password_changed_at = ?
			WHERE id = ? RETURNING username, role`, passwordHash, now, acc.ID).Scan(&acc.Username, &acc.Role); err != nil {
			return err
		}
		if err := s.record(ctx, tx, audit.Account(acc.ID, acc.Username), audit.ResetUsed, audit.AccountTarget(acc.ID, acc.Username), nil); err != nil {
			return err
		}
		sess, err = s.newSession(ctx, tx, acc.ID)
		return err
	})
	if err != nil {
		return Account{}, Session{}, err
	}
	s.logger.Info("password reset link used", "username", acc.Username)
	return acc, sess, nil
}

// Close ends the Account id for good: it can no longer log in, its Sessions
// end, and its username is free again. What it did stays in the audit log.
func (s *Service) Close(ctx context.Context, by Account, id int64) error {
	var name string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		target, err := beginAction(ctx, tx, by, id)
		if err != nil {
			return err
		}
		name = target.username
		if target.role == RoleAdmin {
			if n, err := otherAdmins(ctx, tx, id); err != nil {
				return err
			} else if n == 0 {
				return ErrLastAdmin
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE accounts SET closed_at = ?, closed_by = ? WHERE id = ?", s.now().Unix(), by.ID, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ?", id); err != nil {
			return err
		}
		if err := s.record(ctx, tx, audit.Account(by.ID, by.Username), audit.AccountClosed, audit.AccountTarget(id, name), nil); err != nil {
			return err
		}
		if err := s.cancelResets(ctx, tx, audit.Server, "account_id = ?", id); err != nil {
			return err
		}
		return s.cancelLinksOf(ctx, tx, id)
	})
	if err != nil {
		return err
	}
	s.logger.Info("account closed", "username", name, "by", by.Username)
	return nil
}

// Get returns the open Account id.
func (s *Service) Get(ctx context.Context, id int64) (AccountInfo, error) {
	var a AccountInfo
	var created int64
	err := s.db.QueryRowContext(ctx, "SELECT id, username, role, created_at FROM accounts WHERE id = ? AND closed_at IS NULL", id).
		Scan(&a.ID, &a.Username, &a.Role, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountInfo{}, ErrNoAccount
	}
	a.CreatedAt = time.Unix(created, 0)
	return a, err
}
