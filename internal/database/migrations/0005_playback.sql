-- What the list of Recordings and their playback need. Server times are Unix
-- seconds; times by the phone's clock are Unix milliseconds.

-- media: what places a Segment on the timeline of its Recording, read from
-- its MP4 at reception (JSON: the key of its initialization segment, and the
-- time scale, duration and delay of each track). NULL while not yet read, or
-- when its MP4 cannot be read. altered_at: when the server found the Segment
-- altered (file changed, gone, or MP4 unreadable); a finding kept for good.
ALTER TABLE segments ADD COLUMN media TEXT;
ALTER TABLE segments ADD COLUMN altered_at INTEGER;

-- A summary of each Recording, to sort, filter and list it without reading
-- its Segments, brought up to date at each reception.
ALTER TABLE recordings ADD COLUMN started_at INTEGER NOT NULL DEFAULT 0;  -- capture of its lowest Segment received (ms), or its creation by the server
ALTER TABLE recordings ADD COLUMN received_segments INTEGER NOT NULL DEFAULT 0;
ALTER TABLE recordings ADD COLUMN highest_segment INTEGER;                -- number of its highest Segment received
ALTER TABLE recordings ADD COLUMN altered_segments INTEGER NOT NULL DEFAULT 0;
ALTER TABLE recordings ADD COLUMN last_segment_at INTEGER;                -- reception of its latest Segment
ALTER TABLE recordings ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0; -- of its timeline, holes included

UPDATE recordings SET
    started_at = COALESCE(
        (SELECT captured_at FROM segments WHERE recording_id = recordings.id ORDER BY number LIMIT 1),
        created_at * 1000),
    received_segments = (SELECT COUNT(*) FROM segments WHERE recording_id = recordings.id),
    highest_segment = (SELECT MAX(number) FROM segments WHERE recording_id = recordings.id),
    last_segment_at = (SELECT MAX(received_at) FROM segments WHERE recording_id = recordings.id);
-- Their durations are filled in at startup, once their Segments are read.

CREATE INDEX recordings_by_date ON recordings (started_at, id);
