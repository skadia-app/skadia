-- A switch is independent of the schedule: it also stops manual loads and
-- reading a stored snapshot. Only the administrator can change it.
CREATE TABLE geo_notice_switches (
    key text PRIMARY KEY,
    enabled boolean NOT NULL DEFAULT true,
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
INSERT INTO geo_notice_switches(key) VALUES ('weather_dwd');
INSERT INTO skadia_rules.class(rel,kind) VALUES ('geo_notice_switches','catalog');
INSERT INTO skadia_rules.purpose(task,rel,rights,locks) VALUES
    ('admin','geo_notice_switches','SELECT, UPDATE (enabled, changed_at)',false),
    ('maps','geo_notice_switches','SELECT',true);
INSERT INTO skadia_rules.tool_limit(rel,deny_read) VALUES ('geo_notice_switches',true);

ALTER TABLE geo_notice_sources
    ADD COLUMN reserved_at timestamptz,
    ADD COLUMN next_request_at timestamptz,
    ADD COLUMN loaded_from timestamptz,
    ADD COLUMN produced_at timestamptz,
    ADD COLUMN entity_tag text,
    ADD COLUMN load_error text,
    ADD COLUMN failed_at timestamptz,
    ADD COLUMN unmapped integer NOT NULL DEFAULT 0;
ALTER TABLE geo_notices
    DROP CONSTRAINT geo_notices_kind_check,
    ADD CONSTRAINT geo_notices_kind_check CHECK (kind IN ('closure','hint','avalanche','weather')),
    ADD COLUMN weather jsonb,
    ADD CONSTRAINT geo_notices_weather_check CHECK (
        (kind = 'weather') = (weather IS NOT NULL)
        AND (kind <> 'weather' OR (level IS NOT NULL AND level BETWEEN 1 AND 4 AND report IS NULL))
    );
ALTER TABLE geo_notice_areas ADD COLUMN elevation jsonb;
