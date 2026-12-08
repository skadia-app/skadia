-- Optional online place search (internal/geosearch): off by default, users
-- opt in per account.
ALTER TABLE user_enrichment_settings
    ADD COLUMN IF NOT EXISTS geosearch_online_enabled BOOLEAN NOT NULL DEFAULT false;

-- Similar place names of the place search: a trigram index over the places
-- the search covers (a few hundred thousand of the millions of points of
-- interest), so the similarity query reads only their trigrams.
--
-- Migrations run in one transaction before the API starts, so building an
-- index here would block writes to a populated map-data table and delay the
-- start. The index is built here only while the table is empty or small; on
-- a populated table it is left to the required map-data index maintenance
-- (internal/osm/required_indexes.go), which builds missing indexes with
-- CREATE INDEX CONCURRENTLY in the background after the start or through
-- `api ensure-osm-indexes`.
DO $migration$
BEGIN
    IF to_regclass('osm_pois') IS NULL THEN
        RAISE NOTICE 'osm_pois does not exist; idx_osm_pois_place_name_trgm is left to the map-data index maintenance';
    ELSIF EXISTS (SELECT 1 FROM osm_pois OFFSET 100000 LIMIT 1) THEN
        RAISE NOTICE 'osm_pois holds map data; idx_osm_pois_place_name_trgm is built by the map-data index maintenance in the background';
    ELSE
        CREATE INDEX IF NOT EXISTS idx_osm_pois_place_name_trgm
            ON osm_pois USING gin (name gin_trgm_ops)
            WHERE name IS NOT NULL AND category IN ('settlement', 'summit', 'pass');
    END IF;
END
$migration$;
