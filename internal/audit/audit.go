// Package audit keeps the audit log (ADR 0007): who did what in the web
// interface, appended to in the transaction of the action it tells, and never
// changed. Each entry copies what tells its author and its target as they
// were, so that it stays readable once they are gone. It knows neither HTTP
// nor the rules of the other packages.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ActorKind says who acted.
type ActorKind string

const (
	ByAccount  ActorKind = "account"    // an Account of the web interface
	ByServer   ActorKind = "server"     // the server itself: a Purge, an automatic cancellation
	ByOperator ActorKind = "operator"   // the Operator, with reset-password
	BySetup    ActorKind = "setup_code" // whoever typed the Setup code
)

// Actor is the author of an entry.
type Actor struct {
	Kind      ActorKind
	AccountID int64  // for ByAccount
	Name      string // the Account's username then, for ByAccount
}

// Account is the Account id, named name, as an author.
func Account(id int64, name string) Actor { return Actor{Kind: ByAccount, AccountID: id, Name: name} }

var (
	Server   = Actor{Kind: ByServer}
	Operator = Actor{Kind: ByOperator}
	Setup    = Actor{Kind: BySetup}
)

// Action is what an entry tells.
type Action string

const (
	View                Action = "view"
	DownloadStarted     Action = "download_started"
	DownloadInterrupted Action = "download_interrupted" // its details name the entry of the start
	Deletion            Action = "deletion"
	Restoration         Action = "restoration"
	Purge               Action = "purge"
	FirstAdmin          Action = "first_admin"
	InvitationCreated   Action = "invitation_created"
	InvitationRenewed   Action = "invitation_renewed"
	InvitationCancelled Action = "invitation_cancelled"
	InvitationAccepted  Action = "invitation_accepted" // its details name the Account made
	RoleChanged         Action = "role_changed"        // its details give the old and new roles
	ResetCreated        Action = "reset_created"
	ResetCancelled      Action = "reset_cancelled"
	ResetUsed           Action = "reset_used"
	OperatorReset       Action = "operator_reset"
	AccountClosed       Action = "account_closed"
	DevicePaired        Action = "device_paired"
	DeviceRevoked       Action = "device_revoked"
)

// Actions lists every Action, in the order a filter offers them.
var Actions = []Action{View, DownloadStarted, DownloadInterrupted, Deletion, Restoration, Purge,
	FirstAdmin, InvitationCreated, InvitationRenewed, InvitationCancelled, InvitationAccepted,
	RoleChanged, ResetCreated, ResetCancelled, ResetUsed, OperatorReset, AccountClosed,
	DevicePaired, DeviceRevoked}

// TargetKind says what an entry is about.
type TargetKind string

const (
	OfRecording  TargetKind = "recording"
	OfAccount    TargetKind = "account"
	OfInvitation TargetKind = "invitation"
	OfDevice     TargetKind = "device"
)

// Target is what an entry is about, with what tells it copied.
type Target struct {
	Kind TargetKind
	ID   string // a Recording's UUID, or the id of the rest
	// A Recording's start and its Device's name; an Account's or Device's
	// name; an Invitation's role and mention.
	StartedAt time.Time
	Device    string
	Name      string
	Role      string
	Mention   string
}

// Recording is the Recording uuid, started at startedAt by device.
func Recording(uuid string, startedAt time.Time, device string) Target {
	return Target{Kind: OfRecording, ID: uuid, StartedAt: startedAt, Device: device}
}

// AccountTarget is the Account id, named name.
func AccountTarget(id int64, name string) Target {
	return Target{Kind: OfAccount, ID: strconv.FormatInt(id, 10), Name: name}
}

// Invitation is the Invitation id, for role, with its mention.
func Invitation(id int64, role, mention string) Target {
	return Target{Kind: OfInvitation, ID: strconv.FormatInt(id, 10), Role: role, Mention: mention}
}

// Device is the Device id, named name.
func Device(id int64, name string) Target {
	return Target{Kind: OfDevice, ID: strconv.FormatInt(id, 10), Name: name}
}

// Entry is one line of the audit log.
type Entry struct {
	ID      int64
	At      time.Time
	Actor   Actor
	Action  Action
	Target  Target
	Details map[string]string
}

type targetDoc struct {
	StartedAt int64  `json:"started_at,omitempty"` // Unix ms
	Device    string `json:"device,omitempty"`
	Name      string `json:"name,omitempty"`
	Role      string `json:"role,omitempty"`
	Mention   string `json:"mention,omitempty"`
}

// Log is the audit log of a database, for those that write to it outside of
// a transaction of theirs, and to read it.
type Log struct {
	db interface {
		Execer
		Querier
	}
}

// New is the audit log of db.
func New(db interface {
	Execer
	Querier
}) *Log {
	return &Log{db: db}
}

// Record appends e: see the function Record.
func (l *Log) Record(ctx context.Context, e Entry) (int64, error) { return Record(ctx, l.db, e) }

// List returns entries: see the function List.
func (l *Log) List(ctx context.Context, f Filter, limit int) ([]Entry, bool, error) {
	return List(ctx, l.db, f, limit)
}

// Execer is the database or a transaction.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Record appends e, at e.At, with q: the transaction of the action it tells,
// when that action writes to the database. It returns the entry's id.
func Record(ctx context.Context, q Execer, e Entry) (int64, error) {
	doc := targetDoc{Device: e.Target.Device, Name: e.Target.Name, Role: e.Target.Role, Mention: e.Target.Mention}
	if !e.Target.StartedAt.IsZero() {
		doc.StartedAt = e.Target.StartedAt.UnixMilli()
	}
	target, err := json.Marshal(doc)
	if err != nil {
		return 0, err
	}
	if e.Details == nil {
		e.Details = map[string]string{}
	}
	details, err := json.Marshal(e.Details)
	if err != nil {
		return 0, err
	}
	var accountID any
	if e.Actor.Kind == ByAccount {
		accountID = e.Actor.AccountID
	}
	res, err := q.ExecContext(ctx, `
		INSERT INTO audit_log (at, actor, account_id, actor_name, action, target, target_id, target_doc, details)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.Unix(), e.Actor.Kind, accountID, e.Actor.Name, e.Action, e.Target.Kind, e.Target.ID, string(target), string(details))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Filter chooses entries. Its zero value chooses them all.
type Filter struct {
	AccountID int64  // entries by this Account; 0 for any author
	Action    Action // empty for any
	Recording string // entries about the Recording of this UUID; empty for any target
	Before    int64  // entries older than this one, the last of the previous page; 0 for the newest
}

// Querier is the database or a transaction.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// List returns the entries f chooses, the newest first, at most limit of
// them, and whether there are more.
func List(ctx context.Context, q Querier, f Filter, limit int) (list []Entry, more bool, err error) {
	var where []string
	var args []any
	if f.AccountID != 0 {
		where, args = append(where, "account_id = ?"), append(args, f.AccountID)
	}
	if f.Action != "" {
		where, args = append(where, "action = ?"), append(args, f.Action)
	}
	if f.Recording != "" {
		where, args = append(where, "target = ? AND target_id = ?"), append(args, OfRecording, f.Recording)
	}
	if f.Before != 0 {
		where, args = append(where, "id < ?"), append(args, f.Before)
	}
	query := "SELECT id, at, actor, COALESCE(account_id, 0), actor_name, action, target, target_id, target_doc, details FROM audit_log"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	rows, err := q.QueryContext(ctx, query, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		var at int64
		var target, details string
		if err := rows.Scan(&e.ID, &at, &e.Actor.Kind, &e.Actor.AccountID, &e.Actor.Name, &e.Action,
			&e.Target.Kind, &e.Target.ID, &target, &details); err != nil {
			return nil, false, err
		}
		e.At = time.Unix(at, 0)
		var doc targetDoc
		if err := json.Unmarshal([]byte(target), &doc); err != nil {
			return nil, false, errors.Join(errors.New("reading an audit entry's target"), err)
		}
		e.Target.Device, e.Target.Name, e.Target.Role, e.Target.Mention = doc.Device, doc.Name, doc.Role, doc.Mention
		if doc.StartedAt != 0 {
			e.Target.StartedAt = time.UnixMilli(doc.StartedAt)
		}
		if err := json.Unmarshal([]byte(details), &e.Details); err != nil {
			return nil, false, errors.Join(errors.New("reading an audit entry's details"), err)
		}
		list = append(list, e)
	}
	if len(list) > limit {
		return list[:limit], true, rows.Err()
	}
	return list, false, rows.Err()
}
