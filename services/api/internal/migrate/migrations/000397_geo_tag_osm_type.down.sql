-- Revert the OSM object type on POIs and activity geo tags.

-- Summit tiles: back to matching visited POIs by osm_id alone. The security
-- settings are restated because CREATE OR REPLACE resets them.
CREATE OR REPLACE FUNCTION summits_mvt(
    z INTEGER, x INTEGER, y INTEGER,
    query_params JSON DEFAULT '{}'
)
RETURNS bytea AS $$
DECLARE
  tile_env geometry;
  bounds   geometry;
  raw_uid  TEXT := NULLIF(TRIM(query_params->>'user_id'), '');
  uid      UUID;
BEGIN
  -- The map layer is not drawn below zoom 10.
  IF z < 10 THEN
    RETURN ''::bytea;
  END IF;

  IF raw_uid ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
    uid := raw_uid::uuid;
  END IF;

  tile_env := ST_TileEnvelope(z, x, y);
  -- Select POIs up to the 64px tile buffer so labels and icons at tile edges
  -- are not cut off.
  bounds := ST_Expand(tile_env, (ST_XMax(tile_env) - ST_XMin(tile_env)) * 64.0 / 4096.0);

  RETURN (
    WITH visited AS (
      SELECT DISTINCT g.osm_id
      FROM activity_geo_tags g
      JOIN activities a ON a.id = g.activity_id
      WHERE uid IS NOT NULL
        AND a.user_id = uid
        AND g.category IN ('summit', 'pass')
        AND g.osm_id IS NOT NULL
    )
    SELECT ST_AsMVT(tile, 'summits', 4096, 'geom')
    FROM (
      SELECT
        p.osm_id,
        p.name,
        p.ele,
        p.subtype,
        p.category AS kind,
        (v.osm_id IS NOT NULL) AS visited,
        ST_AsMVTGeom(
          ST_Transform(ST_PointOnSurface(p.geom), 3857), tile_env, 4096, 64, true
        ) AS geom
      FROM osm_pois p
      LEFT JOIN visited v ON v.osm_id = p.osm_id
      WHERE p.category IN ('summit', 'pass')
        AND p.name IS NOT NULL
        AND p.geom && ST_Transform(bounds, 4326)
    ) tile
    WHERE tile.geom IS NOT NULL
  );
END;
$$ LANGUAGE plpgsql STABLE PARALLEL SAFE
SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

-- The old unique index allows one tag per (activity_id, osm_id). Tags that
-- only differ by OSM type cannot be represented any more: the oldest tag of
-- each group is kept, the others are deleted. Re-running the geo enrichment
-- recreates the tags it still finds.
DROP INDEX IF EXISTS activity_geo_tags_activity_osm_key;

DELETE FROM activity_geo_tags g
WHERE g.osm_id IS NOT NULL
  AND g.id NOT IN (
      SELECT DISTINCT ON (k.activity_id, k.osm_id) k.id
      FROM activity_geo_tags k
      WHERE k.osm_id IS NOT NULL
      ORDER BY k.activity_id, k.osm_id, k.created_at NULLS LAST, k.id
  );

CREATE UNIQUE INDEX IF NOT EXISTS activity_geo_tags_activity_osm_id_key
    ON activity_geo_tags (activity_id, osm_id)
    WHERE osm_id IS NOT NULL;

ALTER TABLE activity_geo_tags DROP CONSTRAINT IF EXISTS activity_geo_tags_osm_type_check;
ALTER TABLE activity_geo_tags DROP COLUMN IF EXISTS osm_type;

ALTER TABLE osm_pois DROP COLUMN IF EXISTS osm_type;
