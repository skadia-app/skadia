-- Legacy correction flags become value decisions; auto-correction setting;
-- stream revision.
--
-- activities.streams_rev counts rewrites of an activity's stored streams. The
-- plausibility check cache keys on it.
--
-- user_enrichment_settings.enable_value_auto_correction lets a user turn off
-- automatic corrections of implausible device values (default on).
--
-- Corrections made before value decisions existed are carried over as user
-- decisions the user has already seen:
--   distance_source = 'computed' -> distance decision, source gps
--   elevation_source = 'dem'     -> elevation decision, source dem
-- The imported (file) values of these activities are unknown at this point;
-- they stay NULL until the next metrics reprocess fills them. A decision
-- stores its source; its value is derived again by every re-check. The
-- rows carry reason code 'migrated' and reason_params {"migrated": 1}: the
-- first re-check replaces the reason code with the check's, the parameter
-- stays while the decision does, and the down migration keys on either.
--
-- elevation_source = 'gps' was written by the old elevation reset, which
-- restores the device altitude; it is normalised to 'device' without a
-- decision. distance_source and elevation_source stay as mirrors of the
-- effective source.
--
-- Every step is idempotent: a re-run inserts nothing and changes nothing.

ALTER TABLE activities
    ADD COLUMN IF NOT EXISTS streams_rev BIGINT NOT NULL DEFAULT 0;

ALTER TABLE user_enrichment_settings
    ADD COLUMN IF NOT EXISTS enable_value_auto_correction BOOLEAN NOT NULL DEFAULT true;

INSERT INTO activity_value_decisions (
    activity_id, user_id, metric, source, origin,
    file_value, file_avg_speed_ms, file_max_speed_ms,
    applied_value, reason_code, reason_params, algorithm_version,
    review_state, acknowledged_at
)
SELECT a.id, a.user_id, 'distance', 'gps', 'user',
       NULL, NULL, NULL,
       a.distance_m, 'migrated', '{"migrated": 1}'::jsonb, 1,
       'acknowledged', now()
FROM activities a
WHERE a.distance_source = 'computed'
ON CONFLICT (activity_id, metric) DO NOTHING;

INSERT INTO activity_value_decisions (
    activity_id, user_id, metric, source, origin,
    file_value, file_loss_value,
    applied_value, applied_loss_value, reason_code, reason_params, algorithm_version,
    review_state, acknowledged_at
)
SELECT a.id, a.user_id, 'elevation', 'dem', 'user',
       NULL, NULL,
       a.elevation_gain_m, a.elevation_loss_m, 'migrated', '{"migrated": 1}'::jsonb, 1,
       'acknowledged', now()
FROM activities a
WHERE a.elevation_source = 'dem'
ON CONFLICT (activity_id, metric) DO NOTHING;

-- chk_distance_source (validated since it was added) only allows 'device'
-- and 'computed'; rows outside it can exist only where the constraint was
-- dropped. They get no decision and are left unchanged.
--
-- Elevation values other than 'gps', 'device', 'recording' and 'dem' are not
-- written by any code path. They are reported and normalised to 'device' like
-- 'gps': left in place they would violate chk_elevation_source on every later
-- update of the activity row.
DO $$
DECLARE
    bad_distance  BIGINT;
    bad_elevation BIGINT;
BEGIN
    SELECT count(*) INTO bad_distance
    FROM activities
    WHERE distance_source IS NOT NULL
      AND distance_source NOT IN ('device', 'computed');
    IF bad_distance > 0 THEN
        RAISE NOTICE 'value_plausibility_legacy_sources: ignored % activities with an unknown distance_source', bad_distance;
    END IF;

    SELECT count(*) INTO bad_elevation
    FROM activities
    WHERE elevation_source IS NOT NULL
      AND elevation_source NOT IN ('gps', 'device', 'recording', 'dem');
    IF bad_elevation > 0 THEN
        RAISE NOTICE 'value_plausibility_legacy_sources: normalised % activities with an unknown elevation_source to device', bad_elevation;
    END IF;
END;
$$;

-- The normalisation renames a value without changing the activity, so it
-- leaves activities.updated_at alone: the updated_at trigger is disabled for
-- this statement only (the migration runs in one transaction, so the
-- trigger is enabled again before it commits).
ALTER TABLE activities DISABLE TRIGGER trg_activities_updated_at;

UPDATE activities
SET elevation_source = 'device'
WHERE elevation_source IS NOT NULL
  AND elevation_source NOT IN ('device', 'recording', 'dem');

ALTER TABLE activities ENABLE TRIGGER trg_activities_updated_at;

-- Mirror domain of the effective elevation source. NOT VALID: existing rows
-- are not scanned; new and updated rows are checked.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'activities'::regclass AND conname = 'chk_elevation_source'
    ) THEN
        ALTER TABLE activities
            ADD CONSTRAINT chk_elevation_source
            CHECK (elevation_source IN ('device', 'recording', 'dem')) NOT VALID;
    END IF;
END;
$$;
