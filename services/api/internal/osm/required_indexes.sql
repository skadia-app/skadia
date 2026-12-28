-- Code generated from services/api/internal/osm/required_indexes.go; DO NOT EDIT.
-- Regenerate: cd services/api && go test ./internal/osm -run TestRequiredIndexesSQLFile -update
--
-- Builds the required indexes of the OSM tables that are missing. Tables
-- that do not exist and indexes with an equivalent valid index under any
-- name are skipped.

CREATE OR REPLACE PROCEDURE pg_temp.skadia_ensure_osm_index(
  p_schema text, p_table text, p_name text, p_unique boolean, p_body text)
LANGUAGE plpgsql AS $osm_index$
DECLARE
  rel regclass := to_regclass(quote_ident(p_schema) || '.' || quote_ident(p_table));
BEGIN
  IF rel IS NULL THEN
    RETURN;
  END IF;
  p_body := replace(replace(p_body, '::geography', '::' || COALESCE((
 SELECT format_type(t.oid,NULL) FROM pg_extension e JOIN pg_type t ON t.typnamespace=e.extnamespace
 WHERE e.extname='postgis' AND t.typname='geography'), 'geography')),
 ' gin_trgm_ops', ' ' || COALESCE((
 SELECT quote_ident(n.nspname) || '.gin_trgm_ops'
 FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace
 JOIN pg_opclass c ON c.opcnamespace=n.oid JOIN pg_am a ON a.oid=c.opcmethod
 WHERE e.extname='pg_trgm' AND c.opcname='gin_trgm_ops' AND a.amname='gin'
 AND NOT pg_opclass_is_visible(c.oid)), 'gin_trgm_ops'));
  IF EXISTS (
    SELECT 1 FROM pg_index i
    WHERE i.indrelid = rel AND i.indisvalid AND (i.indisunique OR NOT p_unique)
      AND regexp_replace(regexp_replace(pg_get_indexdef(i.indexrelid), '^CREATE (UNIQUE )?INDEX \S+ ON (ONLY )?\S+ ', ''), ' WITH \([^)]*\)', '') = p_body
  ) THEN
    RETURN;
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
    WHERE i.indrelid = rel AND c.relname = p_name AND NOT i.indisvalid
  ) THEN
    RAISE NOTICE 'dropping invalid index % on %', p_name, p_table;
    EXECUTE format('DROP INDEX %I.%I', p_schema, p_name);
  END IF;
  RAISE NOTICE 'building index % on %', p_name, p_table;
  EXECUTE format('CREATE %sINDEX IF NOT EXISTS %I ON %I.%I %s',
    CASE WHEN p_unique THEN 'UNIQUE ' ELSE '' END, p_name, p_schema, p_table, p_body);
EXCEPTION
  WHEN undefined_column OR undefined_object THEN
    RAISE NOTICE 'index % on % not built, a column, type or operator class is missing: %', p_name, p_table, SQLERRM;
  WHEN unique_violation THEN
    RAISE WARNING 'index % on % not built, the table holds duplicate values; deduplicate and run this script again: %', p_name, p_table, SQLERRM;
END
$osm_index$;

CALL pg_temp.skadia_ensure_osm_index('public', 'osm_ways', 'osm_ways_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_ways', 'idx_osm_ways_osm_id', true, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_ways', 'idx_osm_ways_name_trgm', false, 'USING gin (name gin_trgm_ops) WHERE (name IS NOT NULL)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_ways', 'idx_osm_ways_name_lower', false, 'USING btree (lower(name) COLLATE "C", name, osm_id) WHERE (name IS NOT NULL)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_summit', false, 'USING gist (geom) WHERE (category = ''summit''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_pass', false, 'USING gist (geom) WHERE (category = ''pass''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_settlement', false, 'USING gist (geom) WHERE (category = ''settlement''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_gastronomy', false, 'USING gist (geom) WHERE (category = ''gastronomy''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_accommodation', false, 'USING gist (geom) WHERE (category = ''accommodation''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_shelter', false, 'USING gist (geom) WHERE (category = ''shelter''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_water_supply', false, 'USING gist (geom) WHERE (category = ''water_supply''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_transport', false, 'USING gist (geom) WHERE (category = ''transport''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_parking', false, 'USING gist (geom) WHERE (category = ''parking''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_viewpoint', false, 'USING gist (geom) WHERE (category = ''viewpoint''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_shop', false, 'USING gist (geom) WHERE (category = ''shop''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_barrier', false, 'USING gist (geom) WHERE (category = ''barrier''::text)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_category', false, 'USING btree (category)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_osm_id', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_name_trgm', false, 'USING gin (name gin_trgm_ops) WHERE (name IS NOT NULL)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_place_name_lower', false, 'USING btree (lower(name) COLLATE "C", name, osm_id) WHERE ((name IS NOT NULL) AND (category = ANY (ARRAY[''settlement''::text, ''summit''::text, ''pass''::text])))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_place_name_trgm', false, 'USING gin (name gin_trgm_ops) WHERE ((name IS NOT NULL) AND (category = ANY (ARRAY[''settlement''::text, ''summit''::text, ''pass''::text])))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pois', 'idx_osm_pois_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_boundaries', 'idx_osm_boundaries_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_boundaries', 'idx_osm_boundaries_admin8', false, 'USING gist (geom) WHERE ((admin_level = 8) AND (boundary_type = ''administrative''::text))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_boundaries', 'osm_boundaries_geog_idx', false, 'USING gist (((geom)::geography))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_boundaries', 'idx_osm_boundaries_osm_id', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_boundaries', 'idx_osm_boundaries_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_forests', 'osm_forests_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_forests', 'idx_osm_forests_osm_id', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_forests', 'idx_osm_forests_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_glaciers', 'osm_glaciers_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_glaciers', 'idx_osm_glaciers_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_landuse', 'idx_osm_landuse_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_landuse', 'idx_osm_landuse_type', false, 'USING btree (landuse)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_landuse', 'idx_osm_landuse_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_lifts', 'osm_lifts_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_lifts', 'osm_lifts_geog_idx', false, 'USING gist (((geom)::geography))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_lifts', 'osm_lifts_osm_id_idx', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_lifts', 'idx_osm_lifts_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_piste_areas', 'idx_osm_piste_areas_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_piste_areas', 'idx_osm_piste_areas_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pistes', 'osm_pistes_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_pistes', 'idx_osm_pistes_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_railways', 'idx_osm_railways_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_railways', 'idx_osm_railways_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_routes', 'osm_routes_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_routes', 'osm_routes_geog_idx', false, 'USING gist (((geom)::geography))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_routes', 'idx_osm_routes_osm_id', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waters', 'osm_waters_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waters', 'osm_waters_geog_idx', false, 'USING gist (((geom)::geography))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waters', 'idx_osm_waters_osm_id', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waters', 'idx_osm_waters_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waterways', 'osm_waterways_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waterways', 'osm_waterways_geog_idx', false, 'USING gist (((geom)::geography))');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waterways', 'idx_osm_waterways_osm_id', false, 'USING btree (osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_waterways', 'idx_osm_waterways_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_wetlands', 'osm_wetlands_geom_idx', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_wetlands', 'idx_osm_wetlands_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_routes', 'idx_osm_routes_source_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_route_members', 'idx_osm_route_members_source_region', false, 'USING btree (source_region)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_route_members', 'idx_osm_route_way_members_route', false, 'USING btree (route_osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_route_members', 'idx_osm_route_way_members_way', false, 'USING btree (way_osm_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_way_regions', 'osm_way_regions_pkey', true, 'USING btree (osm_id, region_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_way_regions', 'idx_osm_way_regions_region', false, 'USING btree (region_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_route_regions', 'osm_route_regions_pkey', true, 'USING btree (osm_id, region_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_route_regions', 'idx_osm_route_regions_region', false, 'USING btree (region_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_country_boundary_edges', 'idx_osm_country_boundary_edges_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_country_boundary_edges', 'idx_osm_country_boundary_edges_boundary', false, 'USING btree (boundary_id)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_country_boundary_cells', 'idx_osm_country_boundary_cells_geom', false, 'USING gist (geom)');
CALL pg_temp.skadia_ensure_osm_index('public', 'osm_country_boundary_cells', 'idx_osm_country_boundary_cells_boundary', false, 'USING btree (boundary_id)');
