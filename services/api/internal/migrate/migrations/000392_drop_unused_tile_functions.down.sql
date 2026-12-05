-- Recreate the functions as their last definitions (peaks_mvt from
-- 000072_fix_mvt_user_id, amenities_mvt from 000076_amenities_mvt). Their bodies
-- read the osm_peaks and osm_amenities tables, which no longer exist, so they
-- are only restored for rollback symmetry and cannot serve tiles. PL/pgSQL does
-- not resolve tables at creation, so this applies on the current schema.

CREATE OR REPLACE FUNCTION peaks_mvt(
    z INTEGER, x INTEGER, y INTEGER,
    query_params JSON DEFAULT '{}'
)
RETURNS bytea AS $$
DECLARE
  bounds  geometry;
  uid     TEXT := NULLIF(TRIM(query_params->>'user_id'), '');
BEGIN
  bounds := ST_TileEnvelope(z, x, y);
  RETURN (
    SELECT ST_AsMVT(tile, 'peaks', 4096, 'geom')
    FROM (
      SELECT
        p.osm_id,
        p.name,
        p.ele,
        p.type,
        ST_AsMVTGeom(ST_Transform(p.geom, 3857), bounds, 4096, 64, true) AS geom,
        CASE
          WHEN uid IS NOT NULL AND EXISTS (
            SELECT 1 FROM activity_geo_tags g
            WHERE g.category IN ('summit','pass')
              AND g.osm_id = p.osm_id
              AND g.activity_id IN (
                SELECT id FROM activities WHERE user_id = uid::uuid
              )
          ) THEN true
          ELSE false
        END AS visited
      FROM osm_peaks p
      WHERE ST_Transform(p.geom, 3857) && bounds
        AND p.name IS NOT NULL
    ) tile
    WHERE tile.geom IS NOT NULL
  );
END;
$$ LANGUAGE plpgsql STABLE PARALLEL SAFE;

CREATE OR REPLACE FUNCTION amenities_mvt(
    z INTEGER, x INTEGER, y INTEGER,
    query_params JSON DEFAULT '{}'
)
RETURNS bytea AS $$
DECLARE
  bounds  geometry;
  uid TEXT := query_params->>'user_id';
BEGIN
  bounds := ST_TileEnvelope(z, x, y);  -- EPSG:3857
  RETURN (
    SELECT ST_AsMVT(tile, 'amenities', 4096, 'geom')
    FROM (
      SELECT
        a.osm_id,
        a.name,
        a.subtype AS poi_type,
        COUNT(DISTINCT s.id) AS visit_count,
        ST_AsMVTGeom(ST_Transform(a.geom, 3857), bounds, 4096, 64, true) AS geom
      FROM osm_amenities a
      JOIN activity_stops s ON s.poi_osm_id = a.osm_id
      JOIN activities act ON act.id = s.activity_id
      WHERE ST_Transform(a.geom, 3857) && bounds
        AND a.subtype IN (
          'restaurant', 'cafe', 'bar', 'pub', 'fast_food', 'food_court',
          'ice_cream', 'biergarten', 'alpine_hut', 'guest_house', 'hostel',
          'hotel', 'kiosk', 'bakery', 'butcher'
        )
        AND (user_id IS NULL OR act.user_id::text = user_id)
      GROUP BY a.osm_id, a.name, a.subtype, a.geom
    ) tile
    WHERE tile.geom IS NOT NULL
  );
END;
$$ LANGUAGE plpgsql STABLE PARALLEL SAFE;
