-- Saddles (natural=saddle) are crossings between two summits, not summits.
-- The import classified them as category 'summit', so they counted as
-- visited summits and were drawn with the summit icon. The import now writes
-- them as category 'pass', type 'natural', subtype 'saddle'; this migration
-- moves the existing rows so no new OSM import is needed.

-- 1. POIs. Only saddles carry subtype 'saddle' in the summit category.
UPDATE osm_pois
SET category = 'pass', type = 'natural'
WHERE category = 'summit' AND subtype = 'saddle';

-- 2. Activity geo tags of visited saddles, matched by OSM identity. Tags
--    whose OSM type is unknown or whose POI is no longer imported cannot be
--    told apart from summits and keep their category until the activity is
--    enriched again.
UPDATE activity_geo_tags g
SET category = 'pass'
WHERE g.category = 'summit'
  AND g.osm_type IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM osm_pois p
      WHERE p.osm_type = g.osm_type
        AND p.osm_id = g.osm_id
        AND p.category = 'pass'
        AND p.subtype = 'saddle'
  );

-- 3. Stops at a saddle keep the POI category of the time they were detected.
UPDATE activity_stops
SET poi_category = 'pass'
WHERE poi_category = 'summit' AND poi_type = 'saddle';
