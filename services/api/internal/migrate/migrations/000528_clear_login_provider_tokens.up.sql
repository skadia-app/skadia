-- The tokens of the login providers are only needed during the login itself.
-- Nothing reads the stored copies, so they are removed. The columns stay for
-- now: a server of the previous version still writes them while it shuts down.
UPDATE oauth_connections
SET access_token = NULL,
    refresh_token = NULL,
    token_expiry = NULL
WHERE access_token IS NOT NULL
   OR refresh_token IS NOT NULL
   OR token_expiry IS NOT NULL;
