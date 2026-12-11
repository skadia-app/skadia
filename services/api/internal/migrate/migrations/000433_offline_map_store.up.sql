-- Offline map store: the published archives of the offline basemap (one per
-- z6 cell plus the world overview), the state of the map and the keys of
-- superseded archives awaiting deletion.
--
-- None of the tables references users; none is readable by skadia_readonly.
-- The archives themselves live in the offline map store (a local directory
-- or a dedicated bucket) under immutable keys:
--   overview/<build>-<rev>.pmtiles
--   cells/6-<x>-<y>/<build>-<rev>.pmtiles

CREATE TABLE geo_offline_state (
    singleton          boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    -- Bumped with every change of a cell's key; readers reload the
    -- manifest when it changes. A publish reserves its rev first, so a key
    -- is never reused.
    manifest_rev       bigint NOT NULL DEFAULT 0 CHECK (manifest_rev >= 0),
    -- Goal of the rolling move: the build every cell is brought to.
    target_build       text CHECK (target_build ~ '^[0-9]{8}$'),
    -- Schema version in the target build's metadata, e.g. '4.15.2'.
    target_schema      text,
    -- A move is in progress; cells built since then count as moved.
    move_since         timestamptz,
    -- An admin asked for a move to the newest build.
    move_requested_at  timestamptz,
    -- The admin confirmed that the manually placed archive may stop being
    -- served.
    legacy_replace_confirmed_at timestamptz,
    -- {worker_id: {code, at}} of failed write probes of the store.
    store_probe_errors jsonb NOT NULL DEFAULT '{}',
    -- Newest upstream build seen, and when the upstream was last asked.
    latest_build       text CHECK (latest_build ~ '^[0-9]{8}$'),
    latest_checked_at  timestamptz,
    -- Measured upstream throughput (moving average).
    bytes_per_second   double precision,
    updated_at         timestamptz NOT NULL DEFAULT now()
);
INSERT INTO geo_offline_state DEFAULT VALUES;

CREATE TABLE geo_offline_cells (
    -- 'overview' or a z6 tile '6/<x>/<y>' in canonical decimal form.
    cell            text PRIMARY KEY
                    CHECK (cell = 'overview' OR cell ~ '^6/(6[0-3]|[1-5][0-9]|[0-9])/(6[0-3]|[1-5][0-9]|[0-9])$'),
    -- Key of the published archive; NULL while the first build of the cell
    -- runs or after it failed.
    key             text CHECK (key ~ '^(overview|cells/6-(6[0-3]|[1-5][0-9]|[0-9])-(6[0-3]|[1-5][0-9]|[0-9]))/[0-9]{8}-(0|[1-9][0-9]*)\.pmtiles$'),
    build           text CHECK (build ~ '^[0-9]{8}$'),
    schema_version  text,
    min_zoom        smallint,
    max_zoom        smallint,
    size_bytes      bigint CHECK (size_bytes >= 0),
    tile_count      bigint CHECK (tile_count >= 0),
    fingerprint     text,
    -- [{area_id, geom_hash, max_zoom}] of the areas the archive holds.
    inputs          jsonb NOT NULL DEFAULT '[]',
    origin          text CHECK (origin IN ('upstream', 'shrink')),
    built_at        timestamptz,
    -- Run building this cell now.
    working_job_id  uuid,
    -- Last failure {code, params, at}; the old key stays served.
    error           jsonb,
    next_attempt_at timestamptz,
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT geo_offline_cells_key_build_check CHECK ((key IS NULL) = (build IS NULL)),
    -- A key carries the build of its row: <prefix>/<build>-<rev>.pmtiles.
    CONSTRAINT geo_offline_cells_key_build_match_check CHECK (
        key IS NULL
        OR substring(key FROM '/([0-9]{8})-[0-9]+\.pmtiles$') IS NOT DISTINCT FROM build
    ),
    -- A key names the cell it is stored under.
    CONSTRAINT geo_offline_cells_key_cell_check CHECK (
        key IS NULL
        OR key LIKE (CASE WHEN cell = 'overview' THEN 'overview' ELSE 'cells/' || replace(cell, '/', '-') END) || '/%'
    ),
    -- The overview holds zoom 0-6, a cell zoom 7-15; a published archive
    -- records both.
    CONSTRAINT geo_offline_cells_zoom_check CHECK (
        (key IS NULL OR (min_zoom IS NOT NULL AND max_zoom IS NOT NULL))
        AND (min_zoom IS NULL OR max_zoom IS NULL OR min_zoom <= max_zoom)
        AND (min_zoom IS NULL OR min_zoom >= CASE WHEN cell = 'overview' THEN 0 ELSE 7 END)
        AND (max_zoom IS NULL OR max_zoom <= CASE WHEN cell = 'overview' THEN 6 ELSE 15 END)
    )
);

-- Superseded keys, deleted from the store after a grace period.
CREATE TABLE geo_offline_garbage (
    key           text PRIMARY KEY
                  CHECK (key ~ '^(overview|cells/6-(6[0-3]|[1-5][0-9]|[0-9])-(6[0-3]|[1-5][0-9]|[0-9]))/[0-9]{8}-(0|[1-9][0-9]*)\.pmtiles$'),
    superseded_at timestamptz NOT NULL DEFAULT now()
);

DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON geo_offline_state FROM skadia_readonly;
        REVOKE ALL ON geo_offline_cells FROM skadia_readonly;
        REVOKE ALL ON geo_offline_garbage FROM skadia_readonly;
    END IF;
END;
$readonly_revoke$;
