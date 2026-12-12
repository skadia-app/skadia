-- Coverage writes use the unique osm_id index. All land use filters,
-- including retail, can use the full geometry index.
DROP INDEX IF EXISTS public.idx_osm_landuse_coverage_geom;
DROP INDEX IF EXISTS public.idx_osm_ways_way_id;
