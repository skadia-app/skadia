-- Exact and prefix name matches of the place search (internal/geosearch).
-- The trigram indexes cannot narrow down short queries; these btree indexes
-- on lower(name) in the "C" collation serve equality and prefix ranges in
-- any database collation. The key (lower(name), name, osm_id) lets the
-- search read the distinct matching names with an index-only scan and fetch
-- the ways of one name in osm_id order without sorting them.
--
-- Migrations run in one transaction before the API starts, so building an
-- index here would block writes to a populated map-data table and delay the
-- start for minutes. The indexes are built here only while a table is empty
-- or small (a fresh installation or a database without imported map data).
-- On a populated table they are left to the required map-data index
-- maintenance (internal/osm/required_indexes.go lists both), which builds
-- missing indexes with CREATE INDEX CONCURRENTLY in the background after
-- the start or through `api ensure-osm-indexes`.
DO $migration$
BEGIN
    IF to_regclass('osm_ways') IS NULL THEN
        RAISE NOTICE 'osm_ways does not exist; idx_osm_ways_name_lower is left to the map-data index maintenance';
    ELSIF EXISTS (SELECT 1 FROM osm_ways OFFSET 100000 LIMIT 1) THEN
        RAISE NOTICE 'osm_ways holds map data; idx_osm_ways_name_lower is built by the map-data index maintenance in the background';
    ELSE
        CREATE INDEX IF NOT EXISTS idx_osm_ways_name_lower
            ON osm_ways ((lower(name) COLLATE "C"), name, osm_id)
            WHERE name IS NOT NULL;
    END IF;

    IF to_regclass('osm_pois') IS NULL THEN
        RAISE NOTICE 'osm_pois does not exist; idx_osm_pois_place_name_lower is left to the map-data index maintenance';
    ELSIF EXISTS (SELECT 1 FROM osm_pois OFFSET 100000 LIMIT 1) THEN
        RAISE NOTICE 'osm_pois holds map data; idx_osm_pois_place_name_lower is built by the map-data index maintenance in the background';
    ELSE
        CREATE INDEX IF NOT EXISTS idx_osm_pois_place_name_lower
            ON osm_pois ((lower(name) COLLATE "C"), name, osm_id)
            WHERE name IS NOT NULL AND category IN ('settlement', 'summit', 'pass');
    END IF;
END
$migration$;
