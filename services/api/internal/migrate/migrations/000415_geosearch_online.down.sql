DROP INDEX IF EXISTS idx_osm_pois_place_name_trgm;
ALTER TABLE user_enrichment_settings DROP COLUMN IF EXISTS geosearch_online_enabled;
