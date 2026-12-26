-- Compute the point before projection and clipping. Neighbouring tiles
-- can then draw the same symbol in their buffers at one world position.
-- The original geometry still supplies the indexed bounding box.
CREATE OR REPLACE FUNCTION public.pois_mvt(z integer, x integer, y integer, query_params json)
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
            ST_AsMVTGeom(ST_Transform(ST_PointOnSurface(p.geom), 3857), ST_TileEnvelope(z, x, y), 4096, 64, true) AS geom
        FROM osm_pois p
        WHERE p.geom && ST_Transform(ST_TileEnvelope(z, x, y, margin => 64.0 / 4096), 4326)
          AND p.category <> 'barrier'
          AND (p.category <> 'parking' OR COALESCE(p.tags->>'access', '') NOT IN ('private', 'no'))
    ) tile
    WHERE tile.geom IS NOT NULL
$$;
