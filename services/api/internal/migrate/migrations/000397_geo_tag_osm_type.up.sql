-- OSM object identity for POIs and activity geo tags.
--
-- OSM numbers nodes, ways and relations independently. osm_pois keeps node
-- and way ids positive and negates relation ids, so a node and a way with the
-- same number share one osm_id. activity_geo_tags stored only that number:
-- visiting a summit node also marked an unrelated way summit with the same
-- number as visited (summit collection, summit tiles), and two tags of one
-- activity that refer to different objects with the same number collided on
-- the (activity_id, osm_id) unique index.
--
-- Both tables gain osm_type ('N' node, 'W' way, 'R' relation); the OSM
-- identity of a POI or tag is (osm_type, osm_id). osm_id keeps its sign
-- convention.

-- 1. osm_pois.osm_type. The import writes it from now on (skadia-osm.lua).
--    The backfill reads the whole table once while osm_pois is locked:
--    relations could be found through the osm_id index, but ways can only be
--    told from nodes by their geometry, which no index covers.
--    Existing rows are derived from how the import created them: nodes are
--    points with a positive id, closed ways are polygons with a positive id,
--    relations have a negated id. The constant default only lets the column be
--    added without rewriting the node rows; it is dropped afterwards so every
--    new row has to state its type.
ALTER TABLE osm_pois ADD COLUMN IF NOT EXISTS osm_type TEXT NOT NULL DEFAULT 'N';

UPDATE osm_pois
SET osm_type = CASE WHEN osm_id < 0 THEN 'R' ELSE 'W' END
WHERE osm_id < 0 OR GeometryType(geom) <> 'POINT';

ALTER TABLE osm_pois ALTER COLUMN osm_type DROP DEFAULT;

ALTER TABLE osm_pois DROP CONSTRAINT IF EXISTS osm_pois_osm_type_check;
ALTER TABLE osm_pois ADD CONSTRAINT osm_pois_osm_type_check CHECK (osm_type IN ('N', 'W', 'R'));

-- 2. activity_geo_tags.osm_type. NULL when the tag has no OSM id, or when the
--    type of an existing tag cannot be determined (see backfill below).
ALTER TABLE activity_geo_tags ADD COLUMN IF NOT EXISTS osm_type TEXT;

ALTER TABLE activity_geo_tags DROP CONSTRAINT IF EXISTS activity_geo_tags_osm_type_check;
ALTER TABLE activity_geo_tags ADD CONSTRAINT activity_geo_tags_osm_type_check
    CHECK (osm_type IS NULL OR (osm_type IN ('N', 'W', 'R') AND osm_id IS NOT NULL));

-- 3. Backfill existing tags from the table the enrichment took them from.
--
-- POI tags (summit, pass, gastronomy, settlement found as a place POI) come
-- from osm_pois with the same osm_id and category. When both a node and a way
-- match, the tag is assigned to the POI whose centroid is closest to the
-- stored tag position (the enrichment stored the POI centroid there); an
-- exact tie, or a tag without position, falls back to the order node, way,
-- relation, because nodes are by far the most common POI type.
UPDATE activity_geo_tags g
SET osm_type = m.osm_type
FROM (
    SELECT DISTINCT ON (t.id) t.id, p.osm_type
    FROM activity_geo_tags t
    JOIN osm_pois p ON p.osm_id = t.osm_id AND p.category = t.category
    WHERE t.osm_id IS NOT NULL
      AND t.osm_type IS NULL
      AND (t.category IN ('summit', 'pass', 'gastronomy')
           OR (t.category = 'settlement' AND t.source IS DISTINCT FROM 'boundary'))
    ORDER BY t.id,
             ST_Distance(ST_Centroid(p.geom), ST_SetSRID(ST_MakePoint(t.lng, t.lat), 4326)) NULLS LAST,
             CASE p.osm_type WHEN 'N' THEN 0 WHEN 'W' THEN 1 ELSE 2 END
) m
WHERE g.id = m.id;

-- POI tags whose POI is no longer imported: only relations have a negative
-- osm_id in osm_pois, so those are certain. A positive id can be a node or a
-- way; it stays NULL instead of guessing, so the tag cannot be matched to the
-- wrong object. The next enrichment of the activity writes the type.
UPDATE activity_geo_tags
SET osm_type = 'R'
WHERE osm_id < 0
  AND osm_type IS NULL
  AND (category IN ('summit', 'pass', 'gastronomy')
       OR (category = 'settlement' AND source IS DISTINCT FROM 'boundary'));

-- Settlements found as administrative boundaries come from osm_boundaries,
-- which the import only fills from relations (stored with a positive id).
UPDATE activity_geo_tags
SET osm_type = 'R'
WHERE category = 'settlement'
  AND source = 'boundary'
  AND osm_id IS NOT NULL
  AND osm_type IS NULL;

-- Rivers and streams come from osm_waterways, which only holds ways.
UPDATE activity_geo_tags
SET osm_type = 'W'
WHERE category = 'flowing_water' AND osm_id IS NOT NULL AND osm_type IS NULL;

-- Forests and lakes come from osm_forests and osm_waters, which store ways and
-- relations with the same positive osm_id and keep the object type only in
-- the import's area_id column (not present on every installation). Their tags
-- are not matched to OSM objects anywhere; their osm_type stays NULL.

-- 4. One tag per OSM object and activity. NULLS NOT DISTINCT keeps the old
--    guarantee for tags whose type stayed unknown: they were unique per
--    (activity_id, osm_id) before and remain so.
DROP INDEX IF EXISTS activity_geo_tags_activity_osm_id_key;
CREATE UNIQUE INDEX IF NOT EXISTS activity_geo_tags_activity_osm_key
    ON activity_geo_tags (activity_id, osm_type, osm_id) NULLS NOT DISTINCT
    WHERE osm_id IS NOT NULL;

-- 5. Summit tiles: a POI is visited when one of the user's summit/pass tags
--    has the same OSM type and id. Otherwise unchanged from the previous
--    definition. CREATE OR REPLACE resets the function's security settings,
--    so they are restated: the function runs with its owner's privileges
--    (it reads row-level-security-protected tables on behalf of the tile
--    server) and with a pinned search_path.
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
