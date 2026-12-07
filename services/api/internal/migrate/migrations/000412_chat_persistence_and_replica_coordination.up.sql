-- Extend chat_messages with structured turn metadata and error markers,
-- and add PostgreSQL-backed coordination tables for multi-replica agent
-- confirmations and rate limits.

ALTER TABLE chat_messages
    ADD COLUMN IF NOT EXISTS metadata JSONB,
    ADD COLUMN IF NOT EXISTS is_error BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE agent_confirmations (
    session_id   UUID        NOT NULL,
    tool_call_id TEXT        NOT NULL,
    user_id      UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    action_id    TEXT        NULL,
    kind         TEXT        NOT NULL DEFAULT 'write_tool'
                             CHECK (kind IN ('write_tool', 'external_read')),
    tool_name    TEXT        NOT NULL,
    args         JSONB       NOT NULL DEFAULT '{}'::jsonb,
    summary      TEXT        NOT NULL DEFAULT '',
    metadata     JSONB       NULL,
    status       TEXT        NOT NULL DEFAULT 'pending'
                             CHECK (status IN ('pending', 'confirmed', 'declined', 'timeout', 'cancelled')),
    source       TEXT        NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at  TIMESTAMPTZ NULL,
    consumed_at  TIMESTAMPTZ NULL,
    PRIMARY KEY (session_id, tool_call_id)
);

CREATE UNIQUE INDEX idx_agent_confirmations_action_id
    ON agent_confirmations (action_id)
    WHERE action_id IS NOT NULL AND action_id <> '';

CREATE INDEX idx_agent_confirmations_expires
    ON agent_confirmations (expires_at);

CREATE INDEX idx_agent_confirmations_user
    ON agent_confirmations (user_id);

ALTER TABLE agent_confirmations ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON agent_confirmations FROM PUBLIC;

CREATE TABLE agent_rate_limits (
    user_id      UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    bucket_key   TEXT        NOT NULL,
    window_start TIMESTAMPTZ NOT NULL,
    count        INTEGER     NOT NULL DEFAULT 1 CHECK (count >= 0),
    expires_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (user_id, bucket_key, window_start)
);

CREATE INDEX idx_agent_rate_limits_expires_at
    ON agent_rate_limits (expires_at);

ALTER TABLE agent_rate_limits ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON agent_rate_limits FROM PUBLIC;

DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON agent_confirmations FROM skadia_readonly;
        REVOKE ALL ON agent_rate_limits FROM skadia_readonly;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_sql_agent') THEN
        REVOKE ALL ON agent_confirmations FROM skadia_sql_agent;
        REVOKE ALL ON agent_rate_limits FROM skadia_sql_agent;
    END IF;
END;
$readonly_revoke$;
