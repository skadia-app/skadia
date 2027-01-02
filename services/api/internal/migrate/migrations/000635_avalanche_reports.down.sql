-- Without the new columns the reports would look like notices without a
-- meaning, and their kind would violate the old check.
DELETE FROM geo_notice_sources s
WHERE key LIKE 'avalanche\_%' AND NOT EXISTS (SELECT FROM geo_notices WHERE source_key = s.key AND kind <> 'avalanche');
DELETE FROM geo_notices WHERE kind = 'avalanche';
ALTER TABLE geo_notice_sources DROP COLUMN unconfirmed;
ALTER TABLE geo_notice_areas DROP COLUMN region, DROP COLUMN names;
ALTER TABLE geo_notices
    DROP COLUMN level,
    DROP COLUMN report,
    DROP CONSTRAINT geo_notices_kind_check,
    ADD CONSTRAINT geo_notices_kind_check CHECK (kind IN ('closure', 'hint'));
