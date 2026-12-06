-- Restores osm_boundaries.country_code (ISO 3166-1 alpha-2, set on country
-- boundaries by the OSM import) on databases whose table lost it.
--
-- 000012_osm_tables created the column, but an osm2pgsql --create import
-- recreates osm_boundaries with only the columns of its Lua schema, which did
-- not include country_code until now. Per-region imports copy only columns
-- present in both the staging and the public table, so without the column the
-- next boundary import could not store the codes. The table itself is
-- optional (no OSM data imported yet), hence IF EXISTS.

ALTER TABLE IF EXISTS public.osm_boundaries ADD COLUMN IF NOT EXISTS country_code TEXT;
