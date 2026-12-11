-- Down migration for value_plausibility_legacy_sources.
--
-- Removes the decisions carried over from legacy correction flags, the
-- elevation source constraint, the auto-correction setting and the stream
-- revision. distance_source / elevation_source keep their mirror values, so
-- the legacy flags ('computed', 'dem') are still in place.
--
-- Not reversible: elevation_source values normalised to 'device' (the old
-- reset value 'gps' and unknown values) are not restored. 'gps' and 'device'
-- both meant the device altitude.
--
-- DATA LOSS WARNING: drops the per-user auto-correction setting.

-- The carried-over decisions keep reason_params {"migrated": 1} after a
-- re-check replaced their reason code.
DELETE FROM activity_value_decisions
WHERE reason_code = 'migrated' OR reason_params ->> 'migrated' IS NOT NULL;

ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_elevation_source;

ALTER TABLE user_enrichment_settings DROP COLUMN IF EXISTS enable_value_auto_correction;

ALTER TABLE activities DROP COLUMN IF EXISTS streams_rev;
