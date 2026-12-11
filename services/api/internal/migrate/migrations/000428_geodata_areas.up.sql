-- Geodata areas: what the admin wants installed per area (geo_areas), the
-- state of the OSM source files (geo_sources) and of the files on the
-- geodata grids (geo_artifacts). Retires the scheduled OSM update in favour
-- of the area refresh.

-- ---------------------------------------------------------------------------
-- 1. Tables. None references users; none is readable by skadia_readonly.
-- ---------------------------------------------------------------------------
CREATE TABLE geo_areas (
    -- Catalogue areas use the region id; rectangles 'area-' || 8 hex chars.
    id                   text PRIMARY KEY CHECK (id ~ '^[a-z0-9-]+$'),
    kind                 text NOT NULL CHECK (kind IN ('catalog', 'bbox')),
    label                text NOT NULL,
    min_lon              double precision NOT NULL,
    min_lat              double precision NOT NULL,
    max_lon              double precision NOT NULL,
    max_lat              double precision NOT NULL,
    features             text[] NOT NULL,
    -- '{}' = all categories the running version knows.
    categories           text[] NOT NULL DEFAULT '{}',
    -- geo_sources ids the OSM data comes from.
    source_ids           text[] NOT NULL DEFAULT '{}',
    auto_update          boolean NOT NULL DEFAULT true,
    -- Bumped on every change that needs work.
    desired_rev          bigint NOT NULL DEFAULT 1,
    -- The desired_rev a successful apply run started from.
    applied_rev          bigint NOT NULL DEFAULT 0,
    -- Set by a refresh; cleared by the run that served it.
    refresh_requested_at timestamptz,
    -- Subset of: reimport, rebuild, redownload, redownload_if_too_old, delete, remove_osm.
    requested_ops        text[] NOT NULL DEFAULT '{}',
    -- Set by an admin action that leaves work pending; cleared by the
    -- attempt that captured it, whatever its outcome.
    manual_requested_at  timestamptz,
    manual_ignore_disk   boolean NOT NULL DEFAULT false,
    -- How far the work in progress has come:
    -- {rev, refresh_at, ops, done, step_started, dem_added, stats}.
    attempt              jsonb NOT NULL DEFAULT '{}',
    -- +1 per successful import; 0 = never imported.
    osm_generation       bigint NOT NULL DEFAULT 0,
    -- = osm_generation once the enrichment finished.
    enriched_generation  bigint NOT NULL DEFAULT 0,
    -- Data timestamp of the oldest source the last import used.
    osm_source_timestamp timestamptz,
    -- Per source id: {sequence, source_timestamp} the last import read.
    osm_imported_sources jsonb NOT NULL DEFAULT '{}',
    -- Per feature: osm_generation it was last built from.
    derived_generation   jsonb NOT NULL DEFAULT '{}',
    -- Run currently applying this area.
    working_job_id       uuid,
    working_step         text,
    -- After a failure: no automatic attempt before this time.
    next_attempt_at      timestamptz,
    -- {code, params, message, step, at}
    last_error           jsonb,
    -- Per step of the last successful run.
    last_run_stats       jsonb NOT NULL DEFAULT '{}',
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    CHECK (min_lon < max_lon AND min_lat < max_lat),
    CHECK (applied_rev <= desired_rev),
    CHECK (requested_ops <@ ARRAY['reimport', 'rebuild', 'redownload', 'redownload_if_too_old', 'delete', 'remove_osm']::text[])
);

-- One row per catalogue source file.
CREATE TABLE geo_sources (
    id                 text PRIMARY KEY CHECK (id ~ '^[a-z0-9-]+$'),
    pbf_url            text NOT NULL,
    replication_url    text,
    state              text NOT NULL CHECK (state IN ('known', 'present', 'failed')),
    -- 'known': remote size; 'present': file size.
    size_bytes         bigint,
    size_checked_at    timestamptz,
    -- Replication sequence and data timestamp the file is at.
    sequence           bigint,
    source_timestamp   timestamptz,
    fetched_at         timestamptz,
    patched_at         timestamptz,
    -- ETag (else Last-Modified) of a download in progress, for continuing it.
    download_validator text,
    error              jsonb,
    updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE geo_artifacts (
    kind          text NOT NULL CHECK (kind IN ('dem_cell', 'brouter_segment', 'routing_tile', 'coverage_tile', 'routing_landmarks')),
    cell          text NOT NULL,
    -- 'empty' = confirmed to have no output; never inferred from a missing file.
    state         text NOT NULL CHECK (state IN ('present', 'empty', 'failed')),
    origin        text CHECK (origin IN ('download', 'build', 'adopted')),
    input_version text,
    built_at      timestamptz,
    size_bytes    bigint,
    error         jsonb,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, cell)
);

DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON geo_areas FROM skadia_readonly;
        REVOKE ALL ON geo_sources FROM skadia_readonly;
        REVOKE ALL ON geo_artifacts FROM skadia_readonly;
    END IF;
END;
$readonly_revoke$;

-- ---------------------------------------------------------------------------
-- 2. The area refresh takes over the OSM update schedule.
--
-- The built-in geodata.refresh starts with the timing, zone and enabled state
-- of the built-in OSM update and asks before a re-download. The disabled state
-- is carried over only from an installation that had imported regions (an
-- admin's choice there); on an installation without any, it only reflects
-- the old default "manual", and the refresh starts enabled, as areas keep
-- themselves current by default. A pending regular due time is carried over;
-- a pending manual, retry or start request is not (the engine computes the
-- next regular time for an enabled built-in without one).
-- ---------------------------------------------------------------------------
INSERT INTO task_schedules (task_key, scope, builtin_key, label, params, kind, interval_seconds,
                            cal_frequency, cal_every, cal_anchor, cal_weekday, cal_day, cal_time,
                            timezone, run_at, event_key, enabled, next_run_at)
SELECT 'geodata.refresh', 'system', 'geodata.refresh', s.label, '{"redownload": "never"}'::jsonb,
       s.kind, s.interval_seconds, s.cal_frequency, s.cal_every, s.cal_anchor, s.cal_weekday,
       s.cal_day, s.cal_time, s.timezone, s.run_at, s.event_key,
       s.enabled OR NOT EXISTS (SELECT 1 FROM osm_import_regions),
       CASE WHEN s.enabled AND s.next_trigger IS NULL THEN s.next_run_at END
  FROM task_schedules s
 WHERE s.builtin_key = 'geodata.osm_update'
ON CONFLICT (builtin_key) DO NOTHING;

-- Schedules an admin added for the OSM update keep working as refresh
-- schedules with the same timing; a paused one stays paused.
INSERT INTO task_schedules (task_key, scope, label, params, kind, interval_seconds,
                            cal_frequency, cal_every, cal_anchor, cal_weekday, cal_day, cal_time,
                            timezone, run_at, event_key, enabled, next_run_at)
SELECT 'geodata.refresh', s.scope, s.label, '{"redownload": "never"}'::jsonb,
       s.kind, s.interval_seconds, s.cal_frequency, s.cal_every, s.cal_anchor, s.cal_weekday,
       s.cal_day, s.cal_time, s.timezone, s.run_at, s.event_key, s.enabled,
       CASE WHEN s.enabled AND s.next_trigger IS NULL THEN s.next_run_at END
  FROM task_schedules s
 WHERE s.task_key = 'geodata.osm_update'
   AND s.builtin_key IS NULL
   AND s.scope = 'system'
   AND NOT s.retired;

-- Every OSM update schedule is retired: never claimed, never seeded again.
UPDATE task_schedules
   SET retired = true,
       next_run_at = NULL,
       next_trigger = NULL,
       rerun_requested = false,
       ignore_window_once = false,
       requested_by = NULL,
       updated_at = now()
 WHERE task_key = 'geodata.osm_update';
