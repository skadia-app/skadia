-- Raster tiles can be loaded through the Skadia server. For the maps of the
-- installation the column exists already, but nothing read it. A map of another
-- kind that has it set loses it, which does not change what it shows.
UPDATE map_layers SET proxy_through_backend = false
WHERE proxy_through_backend AND source_kind <> 'raster_tiles';

ALTER TABLE map_layers
    DROP CONSTRAINT IF EXISTS map_layers_proxy_check,
    ADD CONSTRAINT map_layers_proxy_check
        CHECK (NOT proxy_through_backend OR source_kind = 'raster_tiles');
ALTER TABLE user_map_layers
    ADD COLUMN IF NOT EXISTS proxy_through_backend BOOLEAN NOT NULL DEFAULT false,
    DROP CONSTRAINT IF EXISTS user_map_layers_proxy_check,
    ADD CONSTRAINT user_map_layers_proxy_check
        CHECK (NOT proxy_through_backend OR source_kind = 'raster_tiles');
