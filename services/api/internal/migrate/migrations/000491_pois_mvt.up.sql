-- Vector tiles of the points of interest shown on the map.
--
-- osm_pois also holds barrier nodes (gates, bollards, cattle grids), which
-- are no places to show and made up a large part of the tiles while the tile
-- server published the table directly. All other categories, the layer name
-- and the properties are unchanged.
--
-- The bounding box includes the 64 pixel buffer that ST_AsMVTGeom keeps, so
-- symbols at a tile edge are complete in both tiles.
--
-- The tile server role keeps its SELECT on osm_pois: a tile server that is
-- still running with the previous configuration reads the table until its
-- next restart.
CREATE FUNCTION public.pois_mvt(z integer, x integer, y integer, query_params json)
RETURNS bytea
LANGUAGE sql STABLE PARALLEL SAFE
SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp
AS $$
    SELECT ST_AsMVT(tile, 'pois_mvt', 4096, 'geom', 'id')
    FROM (
        SELECT
            p.id,
            p.osm_id,
            p.name,
            p.category,
            p.subtype,
            p.ele,
            ST_AsMVTGeom(ST_Transform(p.geom, 3857), ST_TileEnvelope(z, x, y), 4096, 64, true) AS geom
        FROM osm_pois p
        WHERE p.geom && ST_Transform(ST_TileEnvelope(z, x, y, margin => 64.0 / 4096), 4326)
          AND p.category <> 'barrier'
    ) tile
    WHERE tile.geom IS NOT NULL
$$;

REVOKE ALL ON FUNCTION public.pois_mvt(integer, integer, integer, json) FROM PUBLIC;

DO $$
BEGIN
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.pois_mvt(integer, integer, integer, json) TO %I',
                   public.skadia_db_role('skadia_tiles'));
END
$$;
