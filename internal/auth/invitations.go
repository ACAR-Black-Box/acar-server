package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acar-black-box/acar-server/internal/audit"
)

// linkTTL is how long the link of an Invitation or a Réinitialisation serves.
const linkTTL = 7 * 24 * time.Hour

const maxMentionLen = 64 // characters, as a Device's name

var (
	// ErrLinkInvalid refuses the link of an Invitation or a Réinitialisation
	// that is unknown, expired, used or cancelled: the person can only ask
	// for a new one, so they look alike.
	ErrLinkInvalid = errors.New("link unknown, expired, used or cancelled")
	// ErrNoInvitation says no Invitation waiting or expired has the id asked for.
	ErrNoInvitation = errors.New("no such invitation")
)

const (
	ErrMentionInvalid InvalidError = "mention_invalid"
	ErrRoleInvalid    InvalidError = "role_invalid"
	ErrUsernameTaken  InvalidError = "username_taken"
)

// Link is a link just made, to show once: the server keeps a hash of its
// token only.
type Link struct {
	ID      int64 // of its Invitation or Réinitialisation
	Token   string
	Role    Role   // for an Invitation
	Mention string // for an Invitation
	Account string // for a Réinitialisation: the username it is for
	Expires time.Time
}

// Invitation is an Invitation as the Accounts page and the acceptance page
// show it.
type Invitation struct {
	ID        int64
	Role      Role
	Mention   string
	CreatedBy string
	CreatedAt time.Time
	Expires   time.Time
}

// Expired reports whether the Invitation can no longer be accepted at now.
func (i Invitation) Expired(now time.Time) bool { return !now.Before(i.Expires) }

func validRole(r Role) bool { return r == RoleAdmin || r == RoleReader }

func validateMention(mention string) error {
	if mention == "" || utf8.RuneCountInString(mention) > maxMentionLen || !utf8.ValidString(mention) ||
		strings.ContainsFunc(mention, unicode.IsControl) {
		return ErrMentionInvalid
	}
	return nil
}

func newLinkToken() (token string, hash []byte) {
	token = base64.RawURLEncoding.EncodeToString(randomBytes(tokenLen))
	hash, _ = hashToken(token)
	return token, hash
}

// Invite makes an Invitation for role, whose mention says who it is for.
func (s *Service) Invite(ctx context.Context, by Account, role Role, mention string) (Link, error) {
	mention = strings.TrimSpace(mention)
	if !validRole(role) {
		return Link{}, ErrRoleInvalid
	}
	if err := validateMention(mention); err != nil {
		return Link{}, err
	}
	token, hash := newLinkToken()
	now := s.now()
	l := Link{Token: token, Role: role, Mention: mention, Expires: now.Add(linkTTL)}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// Only an open Admin invites: one statement checks it and writes.
		err := tx.QueryRowContext(ctx, `
			INSERT INTO invitations (token_hash, role, mention, created_by, created_at, expires_at)
			SELECT ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND closed_at IS NULL)
			RETURNING id`, hash, role, mention, by.ID, now.Unix(), l.Expires.Unix(), by.ID).Scan(&l.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotAdmin
		} else if err != nil {
			return err
		}
		return s.record(ctx, tx, audit.Account(by.ID, by.Username), audit.InvitationCreated,
			audit.Invitation(l.ID, string(role), mention), nil)
	})
	if err != nil {
		return Link{}, err
	}
	s.logger.Info("invitation created", "role", role, "by", by.Username)
	return l, nil
}

// RenewInvitation gives the Invitation id, waiting or expired, a new token
// valid 7 days: the previous link stops serving.
func (s *Service) RenewInvitation(ctx context.Context, by Account, id int64) (Link, error) {
	token, hash := newLinkToken()
	now := s.now()
	l := Link{ID: id, Token: token, Expires: now.Add(linkTTL)}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `
			UPDATE invitations SET token_hash = ?, expires_at = ?
			WHERE id = ? AND accepted_at IS NULL AND cancelled_at IS NULL
			  AND EXISTS (SELECT 1 FROM accounts WHERE id = ? AND role = 'admin' AND closed_at IS NULL)
			RETURNING role, mention`, hash, l.Expires.Unix(), id, by.ID).Scan(&l.Role, &l.Mention)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoInvitation
		} else if err != nil {
			return err
		}
		return s.record(ctx, tx, audit.Account(by.ID, by.Username), audit.InvitationRenewed,
			audit.Invitation(id, string(l.Role), l.Mention), nil)
	})
	if err != nil {
		return Link{}, err
	}
	s.logger.Info("invitation renewed", "role", l.Role, "by", by.Username)
	return l, nil
}

// CancelInvitation makes the Invitation id, waiting or expired, useless for good.
func (s *Service) CancelInvitation(ctx context.Context, by Account, id int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var role, mention string
		err := tx.QueryRowContext(ctx, `
			UPDATE invitations SET cancelled_at = ?, cancelled_by = ?
			WHERE id = ? AND accepted_at IS NULL AND cancelled_at IS NULL
			RETURNING role, mention`, s.now().Unix(), by.ID, id).Scan(&role, &mention)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoInvitation
		} else if err != nil {
			return err
		}
		return s.record(ctx, tx, audit.Account(by.ID, by.Username), audit.InvitationCancelled,
			audit.Invitation(id, role, mention), nil)
	})
	if err != nil {
		return err
	}
	s.logger.Info("invitation cancelled", "by", by.Username)
	return nil
}

// InvitationFor returns the Invitation whose link holds token, if it can
// still be accepted.
func (s *Service) InvitationFor(ctx context.Context, token string) (Invitation, error) {
	hash, ok := hashToken(token)
	if !ok {
		return Invitation{}, ErrLinkInvalid
	}
	var inv Invitation
	var created, expires int64
	err := s.db.QueryRowContext(ctx, `
		SELECT i.id, i.role, i.mention, a.username, i.created_at, i.expires_at
		FROM invitations i JOIN accounts a ON a.id = i.created_by
		WHERE i.token_hash = ? AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at > ?`,
		hash, s.now().Unix()).Scan(&inv.ID, &inv.Role, &inv.Mention, &inv.CreatedBy, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, ErrLinkInvalid
	} else if err != nil {
		return Invitation{}, err
	}
	inv.CreatedAt, inv.Expires = time.Unix(created, 0), time.Unix(expires, 0)
	return inv, nil
}

// Accept accepts the Invitation whose link holds token: it makes an Account
// named username, free among the open Accounts whatever its case, with the
// Invitation's role, and logs it in. Two acceptances of the same link make
// one Account.
func (s *Service) Accept(ctx context.Context, token, username, password, confirm string) (Account, Session, error) {
	hash, ok := hashToken(token)
	if !ok {
		return Account{}, Session{}, ErrLinkInvalid
	}
	if _, err := s.InvitationFor(ctx, token); err != nil {
		return Account{}, Session{}, err
	}
	if err := validateUsername(username); err != nil {
		return Account{}, Session{}, err
	}
	if err := validatePassword(password, confirm); err != nil {
		return Account{}, Session{}, err
	}
	passwordHash, err := s.hasher.hash(ctx, password)
	if err != nil {
		return Account{}, Session{}, err
	}
	acc := Account{Username: username}
	var sess Session
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		// Write first, so that a second acceptance waits for this one, then
		// finds the Invitation accepted.
		var invID int64
		var mention string
		err := tx.QueryRowContext(ctx, `
			UPDATE invitations SET accepted_at = ?
			WHERE token_hash = ? AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at > ?
			  AND EXISTS (SELECT 1 FROM accounts WHERE id = invitations.created_by AND role = 'admin' AND closed_at IS NULL)
			RETURNING id, role, mention`, now, hash, now).Scan(&invID, &acc.Role, &mention)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLinkInvalid
		} else if err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM accounts WHERE username_key = ? AND closed_at IS NULL)",
			usernameKey(username)).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrUsernameTaken
		}
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO accounts (username, username_key, password_hash, role, created_at, password_changed_at, invitation_id)
			VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			username, usernameKey(username), passwordHash, acc.Role, now, now, invID).Scan(&acc.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE invitations SET account_id = ? WHERE id = ?", acc.ID, invID); err != nil {
			return err
		}
		if err := s.record(ctx, tx, audit.Account(acc.ID, acc.Username), audit.InvitationAccepted,
			audit.Invitation(invID, string(acc.Role), mention),
			map[string]string{"account_id": strconv.FormatInt(acc.ID, 10), "username": acc.Username}); err != nil {
			return err
		}
		sess, err = s.newSession(ctx, tx, acc.ID)
		return err
	})
	if err != nil {
		return Account{}, Session{}, err
	}
	s.logger.Info("invitation accepted", "username", acc.Username, "role", acc.Role)
	return acc, sess, nil
}

// Invitations lists the Invitations waiting or expired, the newest first.
func (s *Service) Invitations(ctx context.Context) ([]Invitation, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id, i.role, i.mention, a.username, i.created_at, i.expires_at
		FROM invitations i JOIN accounts a ON a.id = i.created_by
		WHERE i.accepted_at IS NULL AND i.cancelled_at IS NULL
		ORDER BY i.created_at DESC, i.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Invitation
	for rows.Next() {
		var inv Invitation
		var created, expires int64
		if err := rows.Scan(&inv.ID, &inv.Role, &inv.Mention, &inv.CreatedBy, &created, &expires); err != nil {
			return nil, err
		}
		inv.CreatedAt, inv.Expires = time.Unix(created, 0), time.Unix(expires, 0)
		list = append(list, inv)
	}
	return list, rows.Err()
}

// AccountInfo is an Account as the Accounts page shows it.
type AccountInfo struct {
	ID        int64
	Username  string
	Role      Role
	CreatedAt time.Time
	Origin    *Invitation // the Invitation that made it; nil for the first Admin
	ClosedAt  time.Time   // zero while open
	ClosedBy  string
}

// Closed reports whether the Account's Closure took place.
func (a AccountInfo) Closed() bool { return !a.ClosedAt.IsZero() }

// Accounts lists the open Accounts by name, then the closed ones, the latest
// Closure first.
func (s *Service) Accounts(ctx context.Context) ([]AccountInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.username, a.role, a.created_at, COALESCE(a.closed_at, 0), COALESCE(c.username, ''),
		       i.id, COALESCE(i.role, ''), COALESCE(i.mention, ''), COALESCE(ib.username, ''), COALESCE(i.created_at, 0)
		FROM accounts a
		LEFT JOIN accounts c ON c.id = a.closed_by
		LEFT JOIN invitations i ON i.id = a.invitation_id
		LEFT JOIN accounts ib ON ib.id = i.created_by
		ORDER BY a.closed_at IS NOT NULL, a.closed_at DESC, a.username_key, a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []AccountInfo
	for rows.Next() {
		var a AccountInfo
		var created, closed, invCreated int64
		var invID sql.NullInt64
		var inv Invitation
		if err := rows.Scan(&a.ID, &a.Username, &a.Role, &created, &closed, &a.ClosedBy,
			&invID, &inv.Role, &inv.Mention, &inv.CreatedBy, &invCreated); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(created, 0)
		if closed != 0 {
			a.ClosedAt = time.Unix(closed, 0)
		}
		if invID.Valid {
			inv.ID, inv.CreatedAt = invID.Int64, time.Unix(invCreated, 0)
			a.Origin = &inv
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// record appends an entry to the audit log, at the time of the clock.
func (s *Service) record(ctx context.Context, q audit.Execer, actor audit.Actor, action audit.Action, target audit.Target, details map[string]string) error {
	_, err := audit.Record(ctx, q, audit.Entry{At: s.now(), Actor: actor, Action: action, Target: target, Details: details})
	return err
}
