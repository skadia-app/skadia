-- Avalanche reports are notices with a danger level for the regions of a
-- warning service. The new columns stay empty for every other notice.
ALTER TABLE geo_notices
    DROP CONSTRAINT geo_notices_kind_check,
    ADD CONSTRAINT geo_notices_kind_check CHECK (kind IN ('closure', 'hint', 'avalanche')),
    -- The highest danger level of the report, empty when it gives none.
    ADD COLUMN level smallint CHECK (level BETWEEN 1 AND 5),
    -- What the report says besides its texts.
    ADD COLUMN report jsonb;

ALTER TABLE geo_notice_areas
    -- The identifier of a region at the source, and its name by language.
    ADD COLUMN region text,
    ADD COLUMN names jsonb;
CREATE INDEX idx_geo_notice_areas_region ON geo_notice_areas (region) WHERE region IS NOT NULL;

-- The publishers that are missing from a source while their stored notices
-- still apply, each with the time when the source last had them.
ALTER TABLE geo_notice_sources
    ADD COLUMN unconfirmed jsonb NOT NULL DEFAULT '{}';
