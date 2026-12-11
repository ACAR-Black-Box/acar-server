-- Recordings and the Segments received for them. Server times are Unix
-- seconds; times read from a Segment's header are Unix milliseconds by the
-- phone's clock. A Segment's file is in the data directory, under
-- recordings/<uuid>/, and is written before its row: a row always has its file.
CREATE TABLE recordings (
    id                INTEGER PRIMARY KEY,
    uuid              TEXT    NOT NULL UNIQUE,                 -- drawn by the phone, lower case
    device_id         INTEGER NOT NULL REFERENCES devices (id), -- the Device that started it, for good
    mode              INTEGER,                                 -- 0 Video, 1 Audio; unknown until its first Segment
    end_status        TEXT CHECK (end_status IN ('finished', 'interrupted')),
    end_segments      INTEGER,                                 -- number of Segments the end announces
    end_received_at   INTEGER,                                 -- set with the end, which never changes
    created_at        INTEGER NOT NULL
);

CREATE INDEX recordings_by_device ON recordings (device_id);

CREATE TABLE segments (
    recording_id INTEGER NOT NULL REFERENCES recordings (id),
    number       INTEGER NOT NULL,  -- from 0
    sha256       BLOB    NOT NULL,  -- of the whole file, as received and kept
    size         INTEGER NOT NULL,  -- bytes
    captured_at  INTEGER NOT NULL,  -- start of its capture by the phone's clock (ms); that of Segment 0 starts the Recording
    received_at  INTEGER NOT NULL,  -- first reception; a repeated upload never changes it
    PRIMARY KEY (recording_id, number)
);
