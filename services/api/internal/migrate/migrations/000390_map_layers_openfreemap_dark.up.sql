-- Replace the keyless-broken Carto Dark raster template on default system
-- 'dark' base-map rows with the keyless OpenFreeMap Dark vector style.
-- Rows whose url_template differs from the original default (for example via
-- direct-SQL customization) are left untouched.
UPDATE map_layers
SET source_kind  = 'vector_style',
    url_template = NULL,
    style_url    = 'https://tiles.openfreemap.org/styles/dark',
    attribution  = '&copy; <a href="https://openfreemap.org">OpenFreeMap</a> &copy; <a href="https://openmaptiles.org">OpenMapTiles</a> &copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>',
    min_zoom     = CASE WHEN min_zoom IS NOT NULL THEN LEAST(min_zoom, 19) ELSE NULL END,
    max_zoom     = 19
WHERE key = 'dark'
  AND is_system = true
  AND source_kind = 'raster_tiles'
  AND url_template = 'https://{switch:a,b,c}.basemaps.cartocdn.com/dark_all/{z}/{x}/{y}.png';
