-- Restore the columns empty. Login only needs the provider identity.
ALTER TABLE oauth_connections
    ADD COLUMN access_token BYTEA,
    ADD COLUMN refresh_token BYTEA,
    ADD COLUMN token_expiry TIMESTAMPTZ;
