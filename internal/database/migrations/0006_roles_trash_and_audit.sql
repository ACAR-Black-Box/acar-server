-- Readers, Invitations, Réinitialisations and Closures of Accounts; the
-- Trash of Recordings and the ids of those purged; the audit log. Times are
-- Unix seconds.

-- An Invitation is a single-use link an Admin hands over: whoever opens it
-- before expires_at chooses a username and a password, which makes an
-- Account of role. cancelled_at with cancelled_by NULL: cancelled by the
-- server, when its creator stopped being an open Admin.
CREATE TABLE invitations (
    id           INTEGER PRIMARY KEY,
    token_hash   BLOB    NOT NULL UNIQUE, -- SHA-256 of the link's token; the token itself is never stored
    role         TEXT    NOT NULL CHECK (role IN ('admin', 'reader')),
    mention      TEXT    NOT NULL,        -- who it is for, as the Admin typed it
    created_by   INTEGER NOT NULL REFERENCES accounts (id),
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,        -- moved on by a renewal, with a new token
    accepted_at  INTEGER,
    account_id   INTEGER REFERENCES accounts (id), -- the Account its acceptance made
    cancelled_at INTEGER,
    cancelled_by INTEGER REFERENCES accounts (id)
);

-- The Accounts again, since SQLite cannot drop the uniqueness of a column: a
-- username is now unique among open Accounts only, so that a Closure frees it.
CREATE TABLE accounts_new (
    id                   INTEGER PRIMARY KEY,
    username             TEXT    NOT NULL,        -- as typed when the account was created
    username_key         TEXT    NOT NULL,        -- lower case, for lookups that ignore case
    password_hash        TEXT    NOT NULL,        -- Argon2id, PHC string format; '' while a Réinitialisation waits
    role                 TEXT    NOT NULL CHECK (role IN ('admin', 'reader')),
    must_change_password INTEGER NOT NULL DEFAULT 0,
    created_at           INTEGER NOT NULL,
    password_changed_at  INTEGER NOT NULL,
    invitation_id        INTEGER REFERENCES invitations (id), -- the Invitation that made it, if any
    closed_at            INTEGER,                             -- set by the Closure, which is final
    closed_by            INTEGER REFERENCES accounts (id)
);
INSERT INTO accounts_new (id, username, username_key, password_hash, role, must_change_password, created_at, password_changed_at)
    SELECT id, username, username_key, password_hash, role, must_change_password, created_at, password_changed_at FROM accounts;
DROP TABLE accounts;
ALTER TABLE accounts_new RENAME TO accounts;

CREATE UNIQUE INDEX accounts_open_username ON accounts (username_key) WHERE closed_at IS NULL;

-- A Réinitialisation is a single-use link for an Account to choose a new
-- password. cancelled_by NULL with cancelled_at set: cancelled by the server
-- or by the Operator.
CREATE TABLE password_resets (
    id           INTEGER PRIMARY KEY,
    token_hash   BLOB    NOT NULL UNIQUE,
    account_id   INTEGER NOT NULL REFERENCES accounts (id),
    created_by   INTEGER NOT NULL REFERENCES accounts (id),
    created_at   INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    used_at      INTEGER,
    cancelled_at INTEGER,
    cancelled_by INTEGER REFERENCES accounts (id)
);

CREATE INDEX password_resets_by_account ON password_resets (account_id);

-- A Recording deleted is in the Trash until its Purge (ADR 0006).
ALTER TABLE recordings ADD COLUMN deleted_at INTEGER;
ALTER TABLE recordings ADD COLUMN deleted_by INTEGER REFERENCES accounts (id);

-- The ids of the Recordings purged, kept for good so that none comes back.
CREATE TABLE purged_recordings (
    uuid      TEXT    PRIMARY KEY,
    purged_at INTEGER NOT NULL
);

-- The audit log (ADR 0007): who did what, appended to, never changed. Each
-- entry copies the names that tell its author and its target as they were.
CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY,
    at         INTEGER NOT NULL,
    actor      TEXT    NOT NULL,  -- 'account', 'server', 'operator' or 'setup_code'
    account_id INTEGER,           -- the Account that acted, if one did
    actor_name TEXT    NOT NULL,  -- its username then
    action     TEXT    NOT NULL,
    target     TEXT    NOT NULL,  -- 'recording', 'account', 'invitation' or 'device'
    target_id  TEXT    NOT NULL,  -- its UUID or id
    target_doc TEXT    NOT NULL,  -- JSON: what tells the target, copied
    details    TEXT    NOT NULL   -- JSON: what is proper to the action
);

CREATE INDEX audit_log_by_account ON audit_log (account_id, id);
CREATE INDEX audit_log_by_target ON audit_log (target, target_id, id);

CREATE TRIGGER audit_log_no_update BEFORE UPDATE ON audit_log
BEGIN
    SELECT RAISE(ABORT, 'the audit log is append-only');
END;

CREATE TRIGGER audit_log_no_delete BEFORE DELETE ON audit_log
BEGIN
    SELECT RAISE(ABORT, 'the audit log is append-only');
END;
