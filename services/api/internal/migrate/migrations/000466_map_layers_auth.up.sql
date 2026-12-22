-- The key a map server asks for. The Skadia server sends it, in the address or in
-- the header auth_header, only to the servers in auth_secret_origins.
-- auth_secret_enc is encrypted with SETTINGS_ENCRYPTION_KEY.
ALTER TABLE map_layers
    ADD COLUMN IF NOT EXISTS auth_header TEXT,
    ADD COLUMN IF NOT EXISTS auth_secret_enc TEXT,
    ADD COLUMN IF NOT EXISTS auth_secret_origins TEXT[],
    DROP CONSTRAINT IF EXISTS map_layers_auth_header_check,
    DROP CONSTRAINT IF EXISTS map_layers_auth_origins_check,
    DROP CONSTRAINT IF EXISTS map_layers_auth_proxy_check,
    ADD CONSTRAINT map_layers_auth_header_check
        CHECK (char_length(auth_header) BETWEEN 1 AND 64),
    ADD CONSTRAINT map_layers_auth_origins_check
        CHECK ((auth_secret_enc IS NULL) = (auth_secret_origins IS NULL)),
    ADD CONSTRAINT map_layers_auth_proxy_check
        CHECK (proxy_through_backend OR (auth_header IS NULL AND auth_secret_enc IS NULL));
ALTER TABLE user_map_layers
    ADD COLUMN IF NOT EXISTS auth_header TEXT,
    ADD COLUMN IF NOT EXISTS auth_secret_enc TEXT,
    ADD COLUMN IF NOT EXISTS auth_secret_origins TEXT[],
    DROP CONSTRAINT IF EXISTS user_map_layers_auth_header_check,
    DROP CONSTRAINT IF EXISTS user_map_layers_auth_origins_check,
    DROP CONSTRAINT IF EXISTS user_map_layers_auth_proxy_check,
    ADD CONSTRAINT user_map_layers_auth_header_check
        CHECK (char_length(auth_header) BETWEEN 1 AND 64),
    ADD CONSTRAINT user_map_layers_auth_origins_check
        CHECK ((auth_secret_enc IS NULL) = (auth_secret_origins IS NULL)),
    ADD CONSTRAINT user_map_layers_auth_proxy_check
        CHECK (proxy_through_backend OR (auth_header IS NULL AND auth_secret_enc IS NULL));
