-- Revert saddles (natural=saddle) to the summit category.

UPDATE activity_stops
SET poi_category = 'summit'
WHERE poi_category = 'pass' AND poi_type = 'saddle';

UPDATE activity_geo_tags g
SET category = 'summit'
WHERE g.category = 'pass'
  AND g.osm_type IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM osm_pois p
      WHERE p.osm_type = g.osm_type
        AND p.osm_id = g.osm_id
        AND p.category = 'pass'
        AND p.type = 'natural'
        AND p.subtype = 'saddle'
  );

UPDATE osm_pois
SET category = 'summit', type = 'natural'
WHERE category = 'pass' AND type = 'natural' AND subtype = 'saddle';
