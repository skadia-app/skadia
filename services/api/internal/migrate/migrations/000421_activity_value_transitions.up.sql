-- Pending and failed value source transitions.
--
-- A row is a user's request to change the effective source of one metric
-- of an activity where the change needs background work (a stream rewrite
-- or a re-parse). The row is written in the request's transaction and
-- drained by the user's value_transition lease job, so a request survives
-- a crash and can be resumed by any API process.
--
-- One row per (activity, metric): the latest request wins. requested_at is
-- bumped on every re-request; a worker writes and finishes a row only while
-- requested_at still equals the value it claimed. target_source NULL
-- requests clearing the metric's decision.
--
-- failed_code NULL marks a pending row. A failed row keeps failed_code,
-- last_error and the facts it was measured on (streams_rev, elevation tile
-- fingerprint, coverage) until the next request for the metric; it is not
-- claimed again.
--
-- split_at and split_activity_id (both set or both NULL, only with the
-- elevation target dem) make the row a split of the activity in one step:
-- restore the recorded altitude, split the activity at split_at with
-- split_activity_id as the id of the second part, then apply the elevation
-- model to the first part again. split_activity_id is chosen when the
-- split is requested and is no foreign key: the second part exists only
-- once the split ran.

CREATE TABLE activity_value_transitions (
    activity_id         UUID             NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    user_id             UUID             NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    metric              TEXT             NOT NULL,
    target_source       TEXT,
    requested_at        TIMESTAMPTZ      NOT NULL DEFAULT now(),
    attempts            INT              NOT NULL DEFAULT 0,
    failed_code         TEXT,
    last_error          TEXT,
    failed_streams_rev  BIGINT,
    failed_dem_tiles    TEXT,
    failed_coverage_pct DOUBLE PRECISION,
    split_at            TIMESTAMPTZ,
    split_activity_id   UUID,
    PRIMARY KEY (activity_id, metric),
    CONSTRAINT activity_value_transitions_target_check CHECK (
        (metric = 'distance'  AND (target_source IS NULL OR target_source IN ('file', 'gps')))
     OR (metric = 'elevation' AND (target_source IS NULL OR target_source IN ('file', 'recording', 'dem')))
    ),
    CONSTRAINT activity_value_transitions_split_check CHECK (
        (split_at IS NULL) = (split_activity_id IS NULL)
        AND (split_at IS NULL OR (metric = 'elevation' AND target_source IS NOT DISTINCT FROM 'dem'))
    )
);

CREATE INDEX idx_activity_value_transitions_user
    ON activity_value_transitions (user_id, failed_code, requested_at);

-- user_id must equal the activity's owner.
CREATE OR REPLACE FUNCTION activity_value_transitions_user_match()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    owner_id UUID;
BEGIN
    SELECT user_id INTO owner_id FROM activities WHERE id = NEW.activity_id;
    IF owner_id IS NULL THEN
        RAISE EXCEPTION 'activity_value_transitions_user_match missing referenced row';
    END IF;
    IF NEW.user_id <> owner_id THEN
        RAISE EXCEPTION 'activity_value_transitions_user_match user_id mismatch';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_activity_value_transitions_user_match
BEFORE INSERT OR UPDATE OF user_id, activity_id
ON activity_value_transitions
FOR EACH ROW
EXECUTE FUNCTION activity_value_transitions_user_match();

ALTER TABLE activity_value_transitions ENABLE ROW LEVEL SECURITY;

GRANT SELECT ON activity_value_transitions TO skadia_readonly;

CREATE POLICY user_isolation_direct ON activity_value_transitions
    FOR SELECT TO skadia_readonly
    USING (user_id = current_setting('app.current_user_id')::uuid);
