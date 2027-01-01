-- What identifies the recordings of deleted activities, so that an automatic
-- import can leave them out. Each row holds one of three marks: the file, the
-- Garmin activity ID, or when the recording began and ended. A file can be
-- replaced and an ID added later, so the marks are kept apart. No name, place
-- or measured value is stored.
CREATE TABLE deleted_recordings (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    file_hash text,
    garmin_activity_id bigint,
    started_at timestamptz,
    ended_at timestamptz,
    deleted_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT deleted_recordings_one_mark CHECK (
        num_nonnulls(file_hash, garmin_activity_id, started_at) = 1
        AND (started_at IS NULL) = (ended_at IS NULL)),
    CONSTRAINT deleted_recordings_time_order CHECK (ended_at >= started_at),
    CONSTRAINT deleted_recordings_mark UNIQUE NULLS NOT DISTINCT
        (user_id, file_hash, garmin_activity_id, started_at, ended_at)
);
ALTER TABLE deleted_recordings ENABLE ROW LEVEL SECURITY;

-- The roles of the tools reach the table only through the account.
INSERT INTO skadia_rules.tool_limit(rel, deny_read) VALUES ('deleted_recordings', true);
