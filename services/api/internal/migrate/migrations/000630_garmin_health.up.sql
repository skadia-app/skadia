-- What is fetched of the health values of a Garmin account, one row for each
-- kind of values. A kind without a row is switched off. The rows belong to the
-- connection and end with it, the values stay. Not part of a data export.
CREATE TABLE garmin_health (
    user_id uuid NOT NULL REFERENCES garmin_connections(user_id) ON DELETE CASCADE,
    kind text NOT NULL,
    enabled boolean NOT NULL,
    -- The history has been read from today back to this day, and whether that is
    -- all of it.
    read_back_to date,
    complete boolean NOT NULL DEFAULT false,
    first_day date, -- the first day with a value
    worn_since date, -- of the list of days only: the first one with values of a watch
    -- The recent days were last read in the fetch that began then, and all of the
    -- last year on the day year_read.
    read_at timestamptz,
    year_read date,
    -- Of that year, the days read by a kind with one request for each day.
    read_days date[] NOT NULL DEFAULT '{}',
    -- Days that could not be read or stored.
    skipped_days date[] NOT NULL DEFAULT '{}',
    -- Why the last attempt failed. The next one waits until retry_at, without a
    -- problem only the one for the history or for single days.
    problem text,
    retry_at timestamptz,
    -- When there is something to fetch, NULL for never.
    due_at timestamptz,
    PRIMARY KEY (user_id, kind),
    CONSTRAINT garmin_health_retry CHECK (problem IS NULL OR retry_at IS NOT NULL)
);
ALTER TABLE garmin_health ENABLE ROW LEVEL SECURITY;

-- The roles of the tools do not reach it. The timer starts the fetches that are
-- due.
INSERT INTO skadia_rules.tool_limit(rel, deny_read) VALUES ('garmin_health', true);
INSERT INTO skadia_rules.purpose(task, rel, rights) VALUES ('jobs', 'garmin_health', 'SELECT (user_id,kind,due_at)');
