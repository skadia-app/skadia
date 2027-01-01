-- When and how to fetch the activities of a Garmin account, and what came of it.
ALTER TABLE garmin_connections
    -- Another one after every action of the account. A fetch that began before
    -- leaves the connection alone.
    ADD COLUMN change uuid NOT NULL DEFAULT gen_random_uuid(),
    -- When to fetch again, NULL for only on request.
    ADD COLUMN next_fetch_at timestamptz DEFAULT now(),
    -- In a row: fetches that broke off, waits for which Garmin named no time,
    -- and times that Garmin rejected the key.
    ADD COLUMN failures integer NOT NULL DEFAULT 0,
    ADD COLUMN throttles integer NOT NULL DEFAULT 0,
    ADD COLUMN key_rejections integer NOT NULL DEFAULT 0,
    -- Why the last fetch did not end as planned.
    ADD COLUMN problem text,
    -- The end of the last fetch without a problem, and what it imported.
    ADD COLUMN fetched_at timestamptz,
    ADD COLUMN new_activities integer NOT NULL DEFAULT 0,
    -- What the last comparison counted for the period since, NULL before.
    ADD COLUMN present integer,
    ADD COLUMN missing integer,
    ADD COLUMN failed integer,
    ADD COLUMN skipped integer,
    -- Which notifications the account got.
    ADD COLUMN told_done boolean NOT NULL DEFAULT false,
    ADD COLUMN told_expiry boolean NOT NULL DEFAULT false,
    ADD COLUMN told_key boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT garmin_connections_counts CHECK (num_nulls(present, missing, failed, skipped) IN (0, 4));

ALTER TABLE garmin_entries
    -- Attempts to import the entry that failed or still run. The next one is NULL
    -- after the last.
    ADD COLUMN attempts integer NOT NULL DEFAULT 0,
    ADD COLUMN next_attempt_at timestamptz,
    ADD COLUMN failure text,
    -- The first local day of the recording, to name it.
    ADD COLUMN start_day date,
    DROP CONSTRAINT garmin_entries_not_empty,
    ADD CONSTRAINT garmin_entries_not_empty CHECK (activity_id IS NOT NULL OR wanted_since IS NOT NULL OR attempts > 0),
    ADD CONSTRAINT garmin_entries_attempts CHECK (CASE WHEN attempts > 0 THEN failure IS NOT NULL AND start_day IS NOT NULL
        ELSE num_nonnulls(next_attempt_at, failure, start_day) = 0 END);

-- The timer starts the fetches that are due and reports keys that expire.
INSERT INTO skadia_rules.purpose(task, rel, rights) VALUES
    ('jobs', 'garmin_connections', 'SELECT (user_id,selection_confirmed,paused,key_rejections,throttled_until,next_fetch_at,key_expires_on,told_expiry)');
