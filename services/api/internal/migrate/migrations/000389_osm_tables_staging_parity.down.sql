-- Reverts osm_tables_staging_parity back to the pre-migration schema.
-- WARNING (symmetric lossy rollback, analogous to 000159_osm_pois_mixed_geometry.down.sql):
--   - Drops osm_forests.landuse and osm_waters.water.
--   - Narrows area geom columns back to MultiPolygon via ST_Multi(ST_CollectionExtract(geom, 3))
--     so GeometryCollection values created by ST_MakeValid do not abort rollback.
--   - Deduplicates multi-region rows before restoring PRIMARY KEY / UNIQUE constraints.

ALTER TABLE public.osm_forests DROP COLUMN IF EXISTS landuse;
ALTER TABLE public.osm_waters  DROP COLUMN IF EXISTS water;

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
              postgis_typmod_type(a.atttypmod) <> 'MultiPolygon'
              OR postgis_typmod_srid(a.atttypmod) <> 4326
          )
    LOOP
        EXECUTE format(
            'ALTER TABLE public.%I ALTER COLUMN geom TYPE geometry(MultiPolygon, 4326) USING ST_Multi(ST_CollectionExtract(geom, 3))',
            rec.tbl
        );
    END LOOP;
END $$;

DROP INDEX IF EXISTS public.idx_osm_boundaries_osm_id;
DROP INDEX IF EXISTS public.idx_osm_forests_osm_id;
DROP INDEX IF EXISTS public.idx_osm_waters_osm_id;
DROP INDEX IF EXISTS public.idx_osm_waterways_osm_id;
DROP INDEX IF EXISTS public.idx_osm_route_way_members_route;

DO $$
DECLARE
    tbl TEXT;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['osm_boundaries', 'osm_forests', 'osm_waters', 'osm_waterways'] LOOP
        IF NOT EXISTS (
            SELECT 1
            FROM pg_constraint c
            JOIN pg_class cl ON cl.oid = c.conrelid
            JOIN pg_namespace n ON n.oid = cl.relnamespace
            WHERE n.nspname = 'public' AND cl.relname = tbl AND c.contype = 'p'
        ) THEN
            EXECUTE format(
                'DELETE FROM public.%I a USING public.%I b WHERE a.osm_id = b.osm_id AND a.ctid < b.ctid',
                tbl, tbl
            );
            EXECUTE format('ALTER TABLE public.%I ADD PRIMARY KEY (osm_id)', tbl);
        END IF;
    END LOOP;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class cl ON cl.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        WHERE n.nspname = 'public'
          AND cl.relname = 'osm_lifts'
          AND c.contype = 'u'
          AND array_length(c.conkey, 1) = 1
          AND EXISTS (
              SELECT 1 FROM pg_attribute a
              WHERE a.attrelid = c.conrelid AND a.attnum = c.conkey[1] AND a.attname = 'osm_id'
          )
    ) THEN
        DELETE FROM public.osm_lifts a
        USING public.osm_lifts b
        WHERE a.osm_id = b.osm_id AND a.ctid < b.ctid;
        ALTER TABLE public.osm_lifts ADD CONSTRAINT osm_lifts_osm_id_key UNIQUE (osm_id);
    END IF;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint c
        JOIN pg_class cl ON cl.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = cl.relnamespace
        WHERE n.nspname = 'public'
          AND cl.relname = 'osm_route_way_members'
          AND c.contype = 'p'
    ) THEN
        DELETE FROM public.osm_route_way_members a
        USING public.osm_route_way_members b
        WHERE a.route_osm_id = b.route_osm_id
          AND a.way_osm_id = b.way_osm_id
          AND a.ctid < b.ctid;
        ALTER TABLE public.osm_route_way_members ADD PRIMARY KEY (route_osm_id, way_osm_id);
    END IF;
END $$;
