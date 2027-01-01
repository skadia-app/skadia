-- Keep any sort_order shifts. They preserve the relative order and may
-- have been edited since installation.
DELETE FROM map_layers WHERE source_kind = 'radar_composite';

ALTER TABLE map_layers
    DROP CONSTRAINT map_layers_source_kind_check,
    DROP CONSTRAINT map_layers_url_consistency,
    ADD CONSTRAINT map_layers_source_kind_check CHECK (
        source_kind IN ('raster_tiles','vector_style','protomaps_offline')
    ),
    ADD CONSTRAINT map_layers_url_consistency CHECK (
        (source_kind = 'raster_tiles' AND url_template IS NOT NULL AND style_url IS NULL) OR
        (source_kind = 'vector_style' AND style_url IS NOT NULL AND url_template IS NULL) OR
        (source_kind IN ('protomaps_offline') AND url_template IS NULL AND style_url IS NULL)
    );
