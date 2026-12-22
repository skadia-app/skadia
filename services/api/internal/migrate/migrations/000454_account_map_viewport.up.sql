-- A private map preference follows the account, not the browser profile.
ALTER TABLE users ADD COLUMN map_viewport JSONB
    CHECK (map_viewport IS NULL OR (jsonb_typeof(map_viewport) = 'object' AND octet_length(map_viewport::text) <= 4096));
