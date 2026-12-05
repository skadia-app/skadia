-- Tile function for the map's summit overlay, published as the `summits` tile
-- source (services/martin/config.yaml). The previous peak tile function read
-- the osm_peaks table, which the unified osm_pois schema replaced without a
-- successor, so the overlay had no source to load from.
--
-- Serves named summit and pass POIs from osm_pois (`kind` property: 'summit'
-- or 'pass') and flags the ones the requesting user has visited: a POI counts
-- as visited when one of the user's activities carries a summit/pass geo tag
-- with the same OSM id (the same rule the summit collection uses, which also
-- covers both categories). Polygon POIs are rendered as one point inside the
-- polygon. The tile proxy always sets query_params.user_id to the
-- authenticated user; a missing or malformed id yields visited = false.
--
-- Requirement: the database role of the tile server must read activities and
-- activity_geo_tags without row-level-security restriction. Both tables have
-- RLS enabled (not forced) with policies only for skadia_readonly (see
-- 000111_skadia_readonly), so the tile server must connect as the table owner
-- or another role that bypasses RLS. A role the policies apply to would see
-- no rows and every POI would render as unvisited (tracked in #165).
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
$$ LANGUAGE plpgsql STABLE PARALLEL SAFE;
