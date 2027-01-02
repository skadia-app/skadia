DELETE FROM geo_notice_sources WHERE key = 'weather_dwd';
DELETE FROM geo_notices WHERE kind = 'weather';
ALTER TABLE geo_notice_areas DROP COLUMN elevation;
ALTER TABLE geo_notices
    DROP COLUMN weather,
    DROP CONSTRAINT geo_notices_kind_check,
    ADD CONSTRAINT geo_notices_kind_check CHECK (kind IN ('closure','hint','avalanche'));
ALTER TABLE geo_notice_sources
    DROP COLUMN reserved_at, DROP COLUMN next_request_at, DROP COLUMN loaded_from,
    DROP COLUMN produced_at, DROP COLUMN entity_tag, DROP COLUMN load_error, DROP COLUMN failed_at, DROP COLUMN unmapped;
SELECT skadia_rules.release('geo_notice_switches');
DELETE FROM skadia_rules.purpose WHERE rel = 'geo_notice_switches';
DELETE FROM skadia_rules.tool_limit WHERE rel = 'geo_notice_switches';
DELETE FROM skadia_rules.class WHERE rel = 'geo_notice_switches';
DROP TABLE geo_notice_switches;
