ALTER TABLE user_map_layers
    DROP CONSTRAINT IF EXISTS user_map_layers_proxy_check,
    DROP COLUMN IF EXISTS proxy_through_backend;
ALTER TABLE map_layers
    DROP CONSTRAINT IF EXISTS map_layers_proxy_check;
