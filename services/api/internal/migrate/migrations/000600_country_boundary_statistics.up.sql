-- Work on the map data fills the country boundary index with the rights of
-- its purpose. ANALYZE skips a table its caller does not own and reports
-- success. The owner refreshes these three tables and no others.
CREATE FUNCTION public.skadia_analyze_country_boundaries() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    ANALYZE public.osm_country_boundary_sources, public.osm_country_boundary_edges, public.osm_country_boundary_cells;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_analyze_country_boundaries() FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('public.skadia_analyze_country_boundaries()', '{maps}');
