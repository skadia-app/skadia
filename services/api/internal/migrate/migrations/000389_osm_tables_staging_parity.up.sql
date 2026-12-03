-- Aligns freshly migrated OSM tables with the skadia-osm.lua Flex schema and
-- the per-region source_region multi-region merge contract (000164):
--
-- 1. Drop legacy PRIMARY KEY / UNIQUE constraints (and any standalone UNIQUE
--    indexes) on osm_id for source_region tables (000012 / 000068) and the
--    composite PK on osm_route_way_members (000157). Multi-region border
--    features and way/relation ID overlaps share osm_id values; region
--    lifecycle is managed via DELETE WHERE source_region = $1 and C2-DELETE
--    (existing databases that ran legacy osm2pgsql --create already dropped
--    these constraints).
-- 2. Ensure non-unique B-tree indexes remain present for lookups and deletes.
-- 3. Widen MultiPolygon-only geom columns to geometry(Geometry, 4326) on area
--    tables where skadia-osm.lua inserts both Polygon (closed ways) and
--    MultiPolygon (relations). Guarded via PostGIS typmod helpers
--    (search_path-independent) so tables already using geometry(Geometry, 4326)
--    incur no rewrite.
-- 4. Add missing Lua-defined columns (osm_forests.landuse, osm_waters.water)
--    omitted by 000012_osm_tables.up.sql.

DO $$
DECLARE
    rec RECORD;
BEGIN
    -- Drop PK / UNIQUE constraints solely on osm_id for source_region tables
    -- and the legacy composite PK on osm_route_way_members.
    FOR rec IN
        SELECT c.conrelid::regclass AS tbl, c.conname
        FROM pg_constraint c
        JOIN pg_class cl ON cl.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        WHERE n.nspname = 'public'
          AND cl.relkind IN ('r', 'p')
          AND c.contype IN ('p', 'u')
          AND (
              (
                  cl.relname IN (
                      'osm_boundaries',
                      'osm_forests',
                      'osm_waters',
                      'osm_waterways',
                      'osm_lifts'
                  )
                  AND array_length(c.conkey, 1) = 1
                  AND EXISTS (
                      SELECT 1
                      FROM pg_attribute a
                      WHERE a.attrelid = c.conrelid
                        AND a.attnum = c.conkey[1]
                        AND a.attname = 'osm_id'
                  )
              )
              OR (
                  cl.relname = 'osm_route_way_members'
                  AND c.contype = 'p'
              )
          )
    LOOP
        EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', rec.tbl, rec.conname);
    END LOOP;

    -- Also drop any standalone UNIQUE index solely on (osm_id) for the 5 tables.
    FOR rec IN
        SELECT idx.relname AS idxname
        FROM pg_index i
        JOIN pg_class cl ON cl.oid = i.indrelid
        JOIN pg_class idx ON idx.oid = i.indexrelid
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        WHERE n.nspname = 'public'
          AND cl.relkind IN ('r', 'p')
          AND cl.relname IN (
              'osm_boundaries',
              'osm_forests',
              'osm_waters',
              'osm_waterways',
              'osm_lifts'
          )
          AND i.indisunique
          AND i.indnatts = 1
          AND NOT EXISTS (
              SELECT 1 FROM pg_constraint c WHERE c.conindid = i.indexrelid
          )
          AND EXISTS (
              SELECT 1
              FROM pg_attribute a
              WHERE a.attrelid = cl.oid
                AND a.attnum = i.indkey[0]
                AND a.attname = 'osm_id'
          )
    LOOP
        EXECUTE format('DROP INDEX IF EXISTS public.%I', rec.idxname);
    END LOOP;
END $$;

CREATE INDEX IF NOT EXISTS idx_osm_boundaries_osm_id        ON public.osm_boundaries (osm_id);
CREATE INDEX IF NOT EXISTS idx_osm_forests_osm_id           ON public.osm_forests (osm_id);
CREATE INDEX IF NOT EXISTS idx_osm_waters_osm_id            ON public.osm_waters (osm_id);
CREATE INDEX IF NOT EXISTS idx_osm_waterways_osm_id         ON public.osm_waterways (osm_id);
CREATE INDEX IF NOT EXISTS osm_lifts_osm_id_idx             ON public.osm_lifts (osm_id);
CREATE INDEX IF NOT EXISTS idx_osm_route_way_members_route  ON public.osm_route_way_members (route_osm_id);

DO $$
DECLARE
    rec RECORD;
BEGIN
    FOR rec IN
        SELECT cl.relname AS tbl
        FROM pg_class cl
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        JOIN pg_attribute a ON a.attrelid = cl.oid AND a.attname = 'geom' AND NOT a.attisdropped
        WHERE n.nspname = 'public'
          AND cl.relkind IN ('r', 'p')
          AND cl.relname IN (
              'osm_boundaries',
              'osm_forests',
              'osm_waters',
              'osm_glaciers',
              'osm_wetlands'
          )
          AND (
              postgis_typmod_type(a.atttypmod) <> 'Geometry'
              OR postgis_typmod_srid(a.atttypmod) <> 4326
          )
    LOOP
        EXECUTE format(
            'ALTER TABLE public.%I ALTER COLUMN geom TYPE geometry(Geometry, 4326)',
            rec.tbl
        );
    END LOOP;
END $$;

ALTER TABLE public.osm_forests ADD COLUMN IF NOT EXISTS landuse TEXT;
ALTER TABLE public.osm_waters  ADD COLUMN IF NOT EXISTS water TEXT;
