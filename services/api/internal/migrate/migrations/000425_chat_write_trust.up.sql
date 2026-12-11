-- Write-trust levels for the chat agent: per-user, per-model levels that let
-- confirmed write tools run without a click, plus per-session state and the
-- confirmation source in the audit trail.

CREATE TABLE chat_write_trust (
    user_id       UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- SHA-256 (lowercase hex) over backend type, API host, API path and model
    -- name of the resolved tool model; the host is never stored in clear text.
    identity_hash TEXT        NOT NULL,
    model_label   TEXT        NOT NULL,
    level         TEXT        NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, identity_hash),
    CONSTRAINT chat_write_trust_level_check
        CHECK (level IN ('auto_single', 'auto_all')),
    CONSTRAINT chat_write_trust_identity_hash_check
        CHECK (identity_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT chat_write_trust_model_label_check
        CHECK (char_length(model_label) BETWEEN 1 AND 200)
);

ALTER TABLE chat_write_trust ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_write_trust FORCE ROW LEVEL SECURITY;

GRANT SELECT ON chat_write_trust TO skadia_readonly;

CREATE POLICY cwt_read ON chat_write_trust
    FOR SELECT TO skadia_readonly
    USING (user_id = current_setting('app.current_user_id', true)::uuid);

CREATE POLICY cwt_rw ON chat_write_trust
    FOR ALL TO PUBLIC
    USING (user_id = current_setting('app.current_user_id', true)::uuid)
    WITH CHECK (user_id = current_setting('app.current_user_id', true)::uuid);

-- auto_confirm_identity: set means "auto_single for this session" for the
-- model with this identity hash. foreign_content_seen_at: first time a tool
-- result with third-party text reached the model in this session.
ALTER TABLE chat_sessions
    ADD COLUMN auto_confirm_identity TEXT NULL,
    ADD COLUMN foreign_content_seen_at TIMESTAMPTZ NULL,
    ADD CONSTRAINT chat_sessions_auto_confirm_identity_check
        CHECK (auto_confirm_identity IS NULL OR auto_confirm_identity ~ '^[0-9a-f]{64}$');

ALTER TABLE agent_audit_log
    ADD COLUMN confirmation_source TEXT NULL,
    ADD CONSTRAINT agent_audit_log_confirmation_source_check
        CHECK (confirmation_source IS NULL OR confirmation_source IN (
            'user', 'declined', 'cancelled', 'timeout',
            'auto_single', 'auto_all', 'auto_session'
        ));

ALTER TABLE agent_confirmations
    ADD CONSTRAINT agent_confirmations_source_check
        CHECK (source IS NULL OR source IN (
            'user', 'declined', 'cancelled', 'timeout',
            'auto_single', 'auto_all', 'auto_session'
        ));
