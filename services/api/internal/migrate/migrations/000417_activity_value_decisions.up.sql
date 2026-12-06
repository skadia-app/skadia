-- Value decisions, device value rules and the plausibility check cache.
--
-- activity_value_decisions holds one row per (activity, metric) once the
-- plausibility check has run for the activity. The decision columns (source,
-- origin) are nullable: a row without a decision still carries the imported
-- file value, its origin, the check verdict and the review state. With no
-- decision the file value applies.
--
-- device_value_rules stores per-device policies for the governed metrics.
--
-- activity_value_check_cache holds regenerable check results keyed by an
-- input hash.
--
-- background_jobs gains a resumable cursor and a lease so a restarted or
-- second API process can resume a job without running it twice.

-- ---------------------------------------------------------------------------
-- activity_value_decisions
-- ---------------------------------------------------------------------------
CREATE TABLE activity_value_decisions (
    activity_id         UUID             NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    user_id             UUID             NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    metric              TEXT             NOT NULL
        CHECK (metric IN ('distance', 'elevation', 'moving_time')),

    -- Decision; both NULL = no decision, the file value applies.
    source              TEXT
        CHECK (source IN ('file', 'gps', 'recording', 'dem', 'group')),
    origin              TEXT
        CHECK (origin IN ('auto', 'user', 'device_rule')),
    source_activity_id  UUID             REFERENCES activities(id) ON DELETE SET NULL,
    rule_device_id      UUID             REFERENCES devices(id) ON DELETE SET NULL,

    -- Check outcome and notice.
    verdict             TEXT
        CHECK (verdict IN ('impossible', 'impossible_unverified', 'notable', 'plausible', 'unknown')),
    reason_code         TEXT,
    reason_params       JSONB,

    -- Values. file_loss_value / applied_loss_value carry the elevation loss
    -- next to the gain; file_avg_speed_ms / file_max_speed_ms are set on the
    -- distance row only.
    file_value          DOUBLE PRECISION,
    file_loss_value     DOUBLE PRECISION,
    file_avg_speed_ms   DOUBLE PRECISION,
    file_max_speed_ms   DOUBLE PRECISION,
    file_origin         TEXT
        CHECK (file_origin IN ('device_session', 'parser_derived', 'stream_min', 'platform', 'edited')),
    applied_value       DOUBLE PRECISION,
    applied_loss_value  DOUBLE PRECISION,
    algorithm_version   INT,

    -- Review; NULL = nothing to review.
    review_state        TEXT
        CHECK (review_state IN ('open', 'acknowledged')),
    acknowledged_at     TIMESTAMPTZ,

    version             INT              NOT NULL DEFAULT 1,
    created_at          TIMESTAMPTZ      NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ      NOT NULL DEFAULT now(),

    PRIMARY KEY (activity_id, metric),
    CONSTRAINT activity_value_decisions_source_origin_pair
        CHECK ((source IS NULL) = (origin IS NULL))
);

CREATE INDEX idx_activity_value_decisions_user_open
    ON activity_value_decisions (user_id)
    WHERE review_state = 'open';

CREATE INDEX idx_activity_value_decisions_source_activity
    ON activity_value_decisions (source_activity_id)
    WHERE source_activity_id IS NOT NULL;

CREATE INDEX idx_activity_value_decisions_rule_device
    ON activity_value_decisions (rule_device_id)
    WHERE rule_device_id IS NOT NULL;

CREATE TRIGGER trg_activity_value_decisions_updated_at
BEFORE UPDATE ON activity_value_decisions
FOR EACH ROW
EXECUTE FUNCTION set_updated_at();

-- The decision row, its group source activity and its rule device must all
-- belong to the same user. References are checked only when they are set or
-- changed, so the ON DELETE SET NULL actions of source_activity_id and
-- rule_device_id (which update the row while a user's data is being deleted)
-- never look up rows that are already gone. A missing referenced row is left
-- to the foreign key.
CREATE OR REPLACE FUNCTION activity_value_decisions_user_match()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    owner_id         UUID;
    check_activity   BOOLEAN := true;
    check_source     BOOLEAN := true;
    check_device     BOOLEAN := true;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.user_id = OLD.user_id THEN
        check_activity := NEW.activity_id IS DISTINCT FROM OLD.activity_id;
        check_source   := NEW.source_activity_id IS DISTINCT FROM OLD.source_activity_id;
        check_device   := NEW.rule_device_id IS DISTINCT FROM OLD.rule_device_id;
    END IF;

    IF check_activity THEN
        SELECT user_id INTO owner_id FROM activities WHERE id = NEW.activity_id;
        IF owner_id IS NULL THEN
            RAISE EXCEPTION 'activity_value_decisions_user_match missing referenced row';
        END IF;
        IF NEW.user_id <> owner_id THEN
            RAISE EXCEPTION 'activity_value_decisions_user_match user_id mismatch';
        END IF;
    END IF;

    IF check_source AND NEW.source_activity_id IS NOT NULL THEN
        SELECT user_id INTO owner_id FROM activities WHERE id = NEW.source_activity_id;
        IF FOUND AND NEW.user_id <> owner_id THEN
            RAISE EXCEPTION 'activity_value_decisions_user_match source_activity_id belongs to another user';
        END IF;
    END IF;

    IF check_device AND NEW.rule_device_id IS NOT NULL THEN
        SELECT user_id INTO owner_id FROM devices WHERE id = NEW.rule_device_id;
        IF FOUND AND NEW.user_id <> owner_id THEN
            RAISE EXCEPTION 'activity_value_decisions_user_match rule_device_id belongs to another user';
        END IF;
    END IF;

    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_activity_value_decisions_user_match
BEFORE INSERT OR UPDATE OF user_id, activity_id, source_activity_id, rule_device_id
ON activity_value_decisions
FOR EACH ROW
EXECUTE FUNCTION activity_value_decisions_user_match();

ALTER TABLE activity_value_decisions ENABLE ROW LEVEL SECURITY;

GRANT SELECT ON activity_value_decisions TO skadia_readonly;

CREATE POLICY user_isolation_direct ON activity_value_decisions
    FOR SELECT TO skadia_readonly
    USING (user_id = current_setting('app.current_user_id')::uuid);

-- ---------------------------------------------------------------------------
-- device_value_rules
-- ---------------------------------------------------------------------------
CREATE TABLE device_value_rules (
    user_id     UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id   UUID        NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    metric      TEXT        NOT NULL
        CHECK (metric IN ('distance', 'elevation', 'moving_time')),
    policy      TEXT        NOT NULL
        CHECK (policy IN ('strict', 'trust')),
    -- Informational: firmware the rule was created for.
    firmware    TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),

    PRIMARY KEY (device_id, metric)
);

CREATE INDEX idx_device_value_rules_user
    ON device_value_rules (user_id);

CREATE TRIGGER trg_device_value_rules_updated_at
BEFORE UPDATE ON device_value_rules
FOR EACH ROW
EXECUTE FUNCTION set_updated_at();

CREATE OR REPLACE FUNCTION device_value_rules_user_match()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    device_owner_id UUID;
BEGIN
    SELECT user_id INTO device_owner_id FROM devices WHERE id = NEW.device_id;
    IF device_owner_id IS NULL THEN
        RAISE EXCEPTION 'device_value_rules_user_match missing referenced row';
    END IF;
    IF NEW.user_id <> device_owner_id THEN
        RAISE EXCEPTION 'device_value_rules_user_match user_id mismatch';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_device_value_rules_user_match
BEFORE INSERT OR UPDATE OF user_id, device_id
ON device_value_rules
FOR EACH ROW
EXECUTE FUNCTION device_value_rules_user_match();

ALTER TABLE device_value_rules ENABLE ROW LEVEL SECURITY;

GRANT SELECT ON device_value_rules TO skadia_readonly;

CREATE POLICY user_isolation_direct ON device_value_rules
    FOR SELECT TO skadia_readonly
    USING (user_id = current_setting('app.current_user_id')::uuid);

-- ---------------------------------------------------------------------------
-- activity_value_check_cache (regenerable)
-- ---------------------------------------------------------------------------
CREATE TABLE activity_value_check_cache (
    activity_id  UUID        PRIMARY KEY REFERENCES activities(id) ON DELETE CASCADE,
    user_id      UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    input_hash   TEXT        NOT NULL,
    result       JSONB       NOT NULL,
    computed_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- user_id is the activity owner's (the read-only role's row security keys
-- on it).
CREATE OR REPLACE FUNCTION activity_value_check_cache_user_match()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    owner_id UUID;
BEGIN
    SELECT user_id INTO owner_id FROM activities WHERE id = NEW.activity_id;
    IF owner_id IS NULL THEN
        RAISE EXCEPTION 'activity_value_check_cache_user_match missing referenced row';
    END IF;
    IF NEW.user_id <> owner_id THEN
        RAISE EXCEPTION 'activity_value_check_cache_user_match user_id mismatch';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_activity_value_check_cache_user_match
BEFORE INSERT OR UPDATE OF user_id, activity_id
ON activity_value_check_cache
FOR EACH ROW
EXECUTE FUNCTION activity_value_check_cache_user_match();

ALTER TABLE activity_value_check_cache ENABLE ROW LEVEL SECURITY;

GRANT SELECT ON activity_value_check_cache TO skadia_readonly;

CREATE POLICY user_isolation_direct ON activity_value_check_cache
    FOR SELECT TO skadia_readonly
    USING (user_id = current_setting('app.current_user_id')::uuid);

-- ---------------------------------------------------------------------------
-- background_jobs: resumable cursor and lease
-- ---------------------------------------------------------------------------
ALTER TABLE background_jobs ADD COLUMN IF NOT EXISTS cursor_activity_id UUID;
ALTER TABLE background_jobs ADD COLUMN IF NOT EXISTS locked_by TEXT;
ALTER TABLE background_jobs ADD COLUMN IF NOT EXISTS lease_until TIMESTAMPTZ;
ALTER TABLE background_jobs ADD COLUMN IF NOT EXISTS run_params JSONB;

CREATE INDEX IF NOT EXISTS background_jobs_lease
    ON background_jobs (job_type, lease_until)
    WHERE status = 'running' AND lease_until IS NOT NULL;
