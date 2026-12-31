-- Notices about places that apply for a limited time, such as closed trails.
-- They come from outside, are the same for every account and are replaced as
-- a whole by each load of their source.
CREATE TABLE geo_notice_sources (
    key text PRIMARY KEY,
    -- A new value for each change of the content, never one used before.
    revision uuid NOT NULL DEFAULT gen_random_uuid(),
    -- Counts complete loads, so that a late writer notices a newer one.
    loads bigint NOT NULL DEFAULT 0,
    signal text,
    last_success_at timestamptz,
    -- What the last load left out: unusable entries, entries without a
    -- checked license, and a line for the admin that names them.
    skipped integer NOT NULL DEFAULT 0,
    unlicensed integer NOT NULL DEFAULT 0,
    left_out text NOT NULL DEFAULT ''
);

CREATE TABLE geo_notices (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_key text NOT NULL REFERENCES geo_notice_sources(key) ON DELETE CASCADE,
    external_id text NOT NULL,
    digest text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('closure', 'hint')),
    reason text NOT NULL,
    activities text[] NOT NULL,
    names jsonb NOT NULL,
    descriptions jsonb NOT NULL,
    publisher_id text NOT NULL,
    publisher_name text NOT NULL,
    publisher_url text,
    organization_name text,
    organization_url text,
    license_name text NOT NULL,
    license_uri text NOT NULL,
    url text,
    valid_from timestamptz NOT NULL,
    valid_until timestamptz NOT NULL,
    -- The source knows no end: valid_until is a technical date.
    end_provisional boolean NOT NULL,
    time_zone text NOT NULL,
    -- The day in time_zone on which valid_from lies.
    first_day date NOT NULL,
    day_from time,
    day_until time,
    -- The way sections apply only from their start to their end.
    one_way boolean NOT NULL,
    source_updated_at timestamptz NOT NULL,
    UNIQUE (source_key, external_id),
    CHECK (valid_until > valid_from)
);

CREATE TABLE geo_notice_areas (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    notice_id bigint NOT NULL REFERENCES geo_notices(id) ON DELETE CASCADE,
    geom geometry(Geometry, 4326) NOT NULL,
    symbol geometry(Point, 4326) NOT NULL
);
CREATE INDEX idx_geo_notice_areas_notice ON geo_notice_areas (notice_id);
CREATE INDEX idx_geo_notice_areas_geom ON geo_notice_areas USING gist (geom);

CREATE TABLE geo_notice_ways (
    notice_id bigint NOT NULL REFERENCES geo_notices(id) ON DELETE CASCADE,
    position integer NOT NULL,
    way_id bigint NOT NULL,
    -- Shares of the length of the way. A start behind the end runs against
    -- the order of its nodes.
    start_share double precision NOT NULL CHECK (start_share BETWEEN 0 AND 1),
    end_share double precision NOT NULL CHECK (end_share BETWEEN 0 AND 1),
    PRIMARY KEY (notice_id, position)
);
CREATE INDEX idx_geo_notice_ways_way ON geo_notice_ways (way_id);

INSERT INTO skadia_rules.class(rel, kind)
SELECT unnest(ARRAY['geo_notice_sources', 'geo_notices', 'geo_notice_areas', 'geo_notice_ways']), 'catalog';
INSERT INTO skadia_rules.purpose(task, rel, rights)
SELECT 'maps', unnest(ARRAY['geo_notice_sources', 'geo_notices', 'geo_notice_areas', 'geo_notice_ways']),
       'SELECT, INSERT, UPDATE, DELETE';
-- The texts are written by others; the tools of the assistant do not read them.
INSERT INTO skadia_rules.tool_limit(rel, deny_read)
SELECT unnest(ARRAY['geo_notice_sources', 'geo_notices', 'geo_notice_areas', 'geo_notice_ways']), true;
