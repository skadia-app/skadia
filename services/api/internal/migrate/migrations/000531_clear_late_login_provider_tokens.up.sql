-- A server of the version before could still store tokens of the login providers
-- while it shut down after they were cleared for the first time.
UPDATE oauth_connections
SET access_token = NULL,
    refresh_token = NULL,
    token_expiry = NULL
WHERE access_token IS NOT NULL
   OR refresh_token IS NOT NULL
   OR token_expiry IS NOT NULL;
