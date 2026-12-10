-- The server's settings, Devices and pending Pairings. Times are Unix seconds.
CREATE TABLE settings (
    name  TEXT PRIMARY KEY, -- 'hpke_private_key' (ADR 0003), 'pairing_address'
    value BLOB NOT NULL
);

CREATE TABLE devices (
    id                INTEGER PRIMARY KEY,
    name              TEXT    NOT NULL,        -- as typed by the Admin
    name_key          TEXT    NOT NULL,        -- lower case, to compare names whatever their case
    model             TEXT    NOT NULL,
    app_version       TEXT    NOT NULL,
    upload_token_hash BLOB    NOT NULL UNIQUE, -- SHA-256 of the Upload token; the token itself is never stored
    paired_at         INTEGER NOT NULL,
    paired_by         INTEGER NOT NULL REFERENCES accounts (id),
    last_seen_at      INTEGER,                 -- last request of the Device, if any
    revoked_at        INTEGER,                 -- set by the Revocation, which is final
    revoked_by        INTEGER REFERENCES accounts (id)
);

-- Two Devices that can still upload never share a name.
CREATE UNIQUE INDEX devices_active_name ON devices (name_key) WHERE revoked_at IS NULL;

-- A Pairing waits for the phone until expires_at, then is deleted. Once the
-- phone has paired, device_id and upload_token_hash let it repeat the same
-- request until then.
CREATE TABLE pairings (
    id                INTEGER PRIMARY KEY,
    token_hash        BLOB    NOT NULL UNIQUE, -- SHA-256 of the pairing token in the QR code
    name              TEXT    NOT NULL,
    name_key          TEXT    NOT NULL,
    created_by        INTEGER NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    created_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL,
    device_id         INTEGER REFERENCES devices (id),
    upload_token_hash BLOB
);

CREATE INDEX pairings_by_name ON pairings (name_key);
