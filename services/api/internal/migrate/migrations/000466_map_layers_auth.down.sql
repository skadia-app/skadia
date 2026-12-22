-- The keys are lost. Layers that need one stay switched on and show no tiles until
-- they are changed.
ALTER TABLE user_map_layers
    DROP CONSTRAINT IF EXISTS user_map_layers_auth_header_check,
    DROP CONSTRAINT IF EXISTS user_map_layers_auth_origins_check,
    DROP CONSTRAINT IF EXISTS user_map_layers_auth_proxy_check,
    DROP COLUMN IF EXISTS auth_header,
    DROP COLUMN IF EXISTS auth_secret_enc,
    DROP COLUMN IF EXISTS auth_secret_origins;
ALTER TABLE map_layers
    DROP CONSTRAINT IF EXISTS map_layers_auth_header_check,
    DROP CONSTRAINT IF EXISTS map_layers_auth_origins_check,
    DROP CONSTRAINT IF EXISTS map_layers_auth_proxy_check,
    DROP COLUMN IF EXISTS auth_header,
    DROP COLUMN IF EXISTS auth_secret_enc,
    DROP COLUMN IF EXISTS auth_secret_origins;
