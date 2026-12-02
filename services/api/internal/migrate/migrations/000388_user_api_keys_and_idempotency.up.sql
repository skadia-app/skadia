-- Scoped personal API keys and upload/ingest request idempotency store.

CREATE TABLE user_api_keys (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id      UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT        NOT NULL CHECK (name = trim(name) AND char_length(name) BETWEEN 1 AND 100),
    key_prefix   TEXT        NOT NULL CHECK (char_length(key_prefix) = 12),
    key_hash     TEXT        NOT NULL UNIQUE CHECK (char_length(key_hash) = 64),
    scopes       TEXT[]      NOT NULL CHECK (cardinality(scopes) >= 1),
    expires_at   TIMESTAMPTZ NULL,
    revoked_at   TIMESTAMPTZ NULL,
    revoked_by   UUID        NULL REFERENCES users(id) ON DELETE SET NULL,
    last_used_at TIMESTAMPTZ NULL,
    last_used_ip INET        NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (expires_at IS NULL OR expires_at > created_at),
    CHECK (
        NOT ('admin:full' = ANY(scopes))
        OR (expires_at IS NOT NULL AND expires_at <= created_at + interval '90 days 5 minutes')
    )
);

CREATE INDEX idx_user_api_keys_user_created
    ON user_api_keys (user_id, created_at DESC);

CREATE INDEX idx_user_api_keys_user_active
    ON user_api_keys (user_id)
    WHERE revoked_at IS NULL;

CREATE INDEX idx_user_api_keys_ip_scrub
    ON user_api_keys (last_used_at)
    WHERE last_used_ip IS NOT NULL;

ALTER TABLE user_api_keys ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON user_api_keys FROM PUBLIC;

CREATE TABLE api_idempotency_keys (
    user_id               UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    route                 TEXT        NOT NULL,
    key                   TEXT        NOT NULL CHECK (char_length(key) BETWEEN 1 AND 128),
    claim_token           UUID        NOT NULL,
    request_hash          TEXT        NOT NULL CHECK (char_length(request_hash) = 64),
    status                TEXT        NOT NULL CHECK (status IN ('in_progress', 'completed')),
    response_status_code  SMALLINT    NULL,
    response_content_type TEXT        NULL,
    response_body         BYTEA       NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at            TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '24 hours'),
    PRIMARY KEY (user_id, route, key),
    CHECK (
        (status = 'in_progress' AND response_status_code IS NULL AND response_content_type IS NULL AND response_body IS NULL)
        OR
        (status = 'completed' AND response_status_code IS NOT NULL AND response_content_type IS NOT NULL AND response_body IS NOT NULL)
    )
);

CREATE INDEX idx_api_idempotency_keys_expires_at
    ON api_idempotency_keys (expires_at);

ALTER TABLE api_idempotency_keys ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON api_idempotency_keys FROM PUBLIC;

DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON user_api_keys FROM skadia_readonly;
        REVOKE ALL ON api_idempotency_keys FROM skadia_readonly;
    END IF;
END;
$readonly_revoke$;

-- 24-hour TTL cleanup job; only registered when pg_cron is installed and accessible.
DO $cron_setup$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_cron') THEN
        BEGIN
            PERFORM cron.schedule(
                'api_idemp_gc',
                '0 * * * *',
                'DELETE FROM api_idempotency_keys WHERE expires_at < now()'
            );
        EXCEPTION
            WHEN insufficient_privilege OR undefined_table OR invalid_schema_name THEN
                RAISE NOTICE
                    'pg_cron present but cron.schedule unavailable for current role — api_idempotency_keys TTL cleanup falls back to API hourly ticker';
        END;
    ELSE
        RAISE NOTICE
            'pg_cron not installed — api_idempotency_keys TTL cleanup falls back to API hourly ticker';
    END IF;
END;
$cron_setup$;
