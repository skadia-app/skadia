-- Restore the seeded 'local' layer row (matching 000333 + 000335 + 000337)
-- if absent.
INSERT INTO map_layers (
    key, role, name, source_kind, url_template, style_url, attribution,
    min_zoom, max_zoom, is_system, enabled, sort_order, requires_capability
) VALUES (
    'local', 'base', 'Lokal', 'vector_style',
    NULL, '/api/v1/tiles/style.json', 'Lokale PMTiles',
    0, 16, true, true, 6, 'offline_map'
)
ON CONFLICT (key) DO NOTHING;

-- Revert the 'offline' layer attribution only where it still equals the
-- value installed by the up migration.
UPDATE map_layers
SET attribution = 'Lokale PMTiles via @protomaps/basemaps'
WHERE key = 'offline'
  AND is_system = true
  AND attribution = '<a href="https://protomaps.com">Protomaps</a> &copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>';
