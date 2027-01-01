ALTER TABLE map_layers
    DROP CONSTRAINT map_layers_source_kind_check,
    DROP CONSTRAINT map_layers_url_consistency,
    ADD CONSTRAINT map_layers_source_kind_check CHECK (
        source_kind IN ('raster_tiles','vector_style','protomaps_offline','radar_composite')
    ),
    ADD CONSTRAINT map_layers_url_consistency CHECK (
        (source_kind = 'raster_tiles' AND url_template IS NOT NULL AND style_url IS NULL) OR
        (source_kind = 'vector_style' AND style_url IS NOT NULL AND url_template IS NULL) OR
        (source_kind IN ('protomaps_offline','radar_composite') AND url_template IS NULL AND style_url IS NULL)
    );

-- Layers are drawn in ascending (sort_order, id) order. A new row follows
-- the German radar at its rank. Make room only if another overlay shares it.
WITH radar AS (
    SELECT id, sort_order FROM map_layers WHERE key = 'dwd_rain_radar' AND role = 'overlay'
), tied AS (
    SELECT r.* FROM radar r WHERE EXISTS (
        SELECT 1 FROM map_layers WHERE role = 'overlay' AND sort_order = r.sort_order AND id > r.id
    )
), shifted AS (
    UPDATE map_layers m SET sort_order = m.sort_order + 1
    FROM tied t WHERE m.role = 'overlay' AND (m.sort_order, m.id) > (t.sort_order, t.id)
        AND NOT EXISTS (SELECT 1 FROM map_layers WHERE key = 'eumetnet_radar')
)
INSERT INTO map_layers (
    key, role, name, source_kind, attribution, default_opacity, category, is_system, enabled, sort_order)
SELECT 'eumetnet_radar', 'overlay', 'European rain radar', 'radar_composite',
       'EUMETNET OPERA, <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>',
       80, 'weather', true, true,
       COALESCE((SELECT sort_order FROM radar), (SELECT max(sort_order) FROM map_layers), 0)
ON CONFLICT (key) DO NOTHING;
