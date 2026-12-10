-- Accounts of the web interface, and their Sessions. Times are Unix seconds.
CREATE TABLE accounts (
    id                   INTEGER PRIMARY KEY,
    username             TEXT    NOT NULL,        -- as typed when the account was created
    username_key         TEXT    NOT NULL UNIQUE, -- lower case, for lookups that ignore case
    password_hash        TEXT    NOT NULL,        -- Argon2id, PHC string format
    role                 TEXT    NOT NULL,        -- 'admin'
    must_change_password INTEGER NOT NULL DEFAULT 0,
    created_at           INTEGER NOT NULL,
    password_changed_at  INTEGER NOT NULL
);

CREATE TABLE sessions (
    token_hash   BLOB    PRIMARY KEY, -- SHA-256 of the cookie's token; the token itself is never stored
    account_id   INTEGER NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL
);

CREATE INDEX sessions_by_account ON sessions (account_id);
