CREATE INDEX IF NOT EXISTS idx_osm_ways_way_id ON public.osm_ways (way_id);
CREATE INDEX IF NOT EXISTS idx_osm_landuse_coverage_geom
    ON public.osm_landuse USING gist (geom)
    WHERE landuse IN ('farmland', 'residential', 'industrial', 'commercial', 'quarry', 'military', 'landfill');
