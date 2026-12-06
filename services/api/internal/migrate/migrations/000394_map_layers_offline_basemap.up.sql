-- Remove the obsolete 'local' vector_style layer pointing at the never-served
-- /api/v1/tiles/style.json endpoint. Customized rows with a different style_url
-- are left untouched.
DELETE FROM map_layers
WHERE key = 'local'
  AND is_system = true
  AND source_kind = 'vector_style'
  AND style_url = '/api/v1/tiles/style.json';

-- Update the seeded 'offline' layer attribution to the approved Protomaps and
-- OpenStreetMap HTML link format. Customized attributions are left untouched.
UPDATE map_layers
SET attribution = '<a href="https://protomaps.com">Protomaps</a> &copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>'
WHERE key = 'offline'
  AND is_system = true
  AND attribution = 'Lokale PMTiles via @protomaps/basemaps';
