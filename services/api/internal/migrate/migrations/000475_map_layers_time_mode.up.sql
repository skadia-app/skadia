-- Map services can show their data for different times. time_mode is 'wms' when the
-- address has the parameter TIME={time}, which the browser fills in or leaves out.
ALTER TABLE map_layers
    ADD COLUMN IF NOT EXISTS time_mode TEXT NOT NULL DEFAULT 'none',
    DROP CONSTRAINT IF EXISTS map_layers_time_mode_check,
    DROP CONSTRAINT IF EXISTS map_layers_time_overlay_check,
    ADD CONSTRAINT map_layers_time_mode_check
        CHECK (time_mode IN ('none', 'wms')),
    ADD CONSTRAINT map_layers_time_overlay_check
        CHECK (time_mode = 'none'
               OR (role = 'overlay' AND source_kind = 'raster_tiles' AND NOT proxy_through_backend));
ALTER TABLE user_map_layers
    ADD COLUMN IF NOT EXISTS time_mode TEXT NOT NULL DEFAULT 'none',
    DROP CONSTRAINT IF EXISTS user_map_layers_time_mode_check,
    DROP CONSTRAINT IF EXISTS user_map_layers_time_overlay_check,
    ADD CONSTRAINT user_map_layers_time_mode_check
        CHECK (time_mode IN ('none', 'wms')),
    ADD CONSTRAINT user_map_layers_time_overlay_check
        CHECK (time_mode = 'none'
               OR (role = 'overlay' AND source_kind = 'raster_tiles' AND NOT proxy_through_backend));
