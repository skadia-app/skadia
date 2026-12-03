-- Revert default OpenFreeMap Dark system rows back to the original Carto Dark
-- raster tile template. Rows with a different style_url are left untouched.
UPDATE map_layers
SET source_kind  = 'raster_tiles',
    url_template = 'https://{switch:a,b,c}.basemaps.cartocdn.com/dark_all/{z}/{x}/{y}.png',
    style_url    = NULL,
    attribution  = '&copy; <a href="https://carto.com/attributions">CARTO</a>',
    max_zoom     = 20
WHERE key = 'dark'
  AND is_system = true
  AND source_kind = 'vector_style'
  AND style_url = 'https://tiles.openfreemap.org/styles/dark';
