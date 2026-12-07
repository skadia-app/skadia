-- Summit tiles show the requesting user's visited summits and passes from
-- zoom 7; all named summits and passes stay from zoom 10.
--
-- Below zoom 10 a tile covers too many POIs to read them all by bounding
-- box, so the low-zoom query starts from the user's visited set and looks up
-- each POI by its OSM id. Zoom >= 10 is unchanged from the previous
-- definition. CREATE OR REPLACE resets the function's security settings, so
-- they are restated: the function runs with its owner's privileges (it reads
-- row-level-security-protected tables on behalf of the tile server) and with
-- a pinned search_path.

-- The low-zoom lookup joins osm_pois on (osm_type, osm_id). The osm_id index
-- of an earlier migration serves it (osm_type only filters the few rows that
-- share an id); a full OSM import recreates osm_pois without it, so it is
-- created again here when missing. The post-import index lists create it as
-- well. This migration does not own the index and its down keeps it.
CREATE INDEX IF NOT EXISTS idx_osm_pois_osm_id ON osm_pois (osm_id);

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
  -- Nothing is drawn below zoom 7.
  IF z < 7 THEN
    RETURN ''::bytea;
  END IF;

  IF raw_uid ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
    uid := raw_uid::uuid;
  END IF;

  tile_env := ST_TileEnvelope(z, x, y);
  -- Select POIs up to the 64px tile buffer so labels and icons at tile edges
  -- are not cut off.
  bounds := ST_Expand(tile_env, (ST_XMax(tile_env) - ST_XMin(tile_env)) * 64.0 / 4096.0);

  -- Zoom 7 to 9: only the user's visited summits and passes.
  IF z < 10 THEN
    IF uid IS NULL THEN
      RETURN ''::bytea;
    END IF;

    RETURN (
      WITH visited AS (
        SELECT DISTINCT g.osm_type, g.osm_id
        FROM activity_geo_tags g
        JOIN activities a ON a.id = g.activity_id
        WHERE a.user_id = uid
          AND g.category IN ('summit', 'pass')
          AND g.osm_id IS NOT NULL
          AND g.osm_type IS NOT NULL
      )
      SELECT ST_AsMVT(tile, 'summits', 4096, 'geom')
      FROM (
        SELECT
          p.osm_id,
          p.name,
          p.ele,
          p.subtype,
          p.category AS kind,
          true AS visited,
          ST_AsMVTGeom(
            ST_Transform(ST_PointOnSurface(p.geom), 3857), tile_env, 4096, 64, true
          ) AS geom
        FROM visited v
        JOIN osm_pois p ON p.osm_type = v.osm_type AND p.osm_id = v.osm_id
        WHERE p.category IN ('summit', 'pass')
          AND p.name IS NOT NULL
          AND p.geom && ST_Transform(bounds, 4326)
      ) tile
      WHERE tile.geom IS NOT NULL
    );
  END IF;

  -- Zoom 10 and above: all named summits and passes, flagged as visited when
  -- one of the user's summit/pass tags has the same OSM type and id.
  RETURN (
    WITH visited AS (
      SELECT DISTINCT g.osm_type, g.osm_id
      FROM activity_geo_tags g
      JOIN activities a ON a.id = g.activity_id
      WHERE uid IS NOT NULL
        AND a.user_id = uid
        AND g.category IN ('summit', 'pass')
        AND g.osm_id IS NOT NULL
        AND g.osm_type IS NOT NULL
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
      LEFT JOIN visited v ON v.osm_type = p.osm_type AND v.osm_id = p.osm_id
      WHERE p.category IN ('summit', 'pass')
        AND p.name IS NOT NULL
        AND p.geom && ST_Transform(bounds, 4326)
    ) tile
    WHERE tile.geom IS NOT NULL
  );
END;
$$ LANGUAGE plpgsql STABLE PARALLEL SAFE
SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
