ALTER TABLE oauth_connections
    DROP COLUMN access_token,
    DROP COLUMN refresh_token,
    DROP COLUMN token_expiry;
