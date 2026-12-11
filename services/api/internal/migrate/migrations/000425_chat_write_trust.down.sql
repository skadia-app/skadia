ALTER TABLE agent_confirmations
    DROP CONSTRAINT IF EXISTS agent_confirmations_source_check;

ALTER TABLE agent_audit_log
    DROP CONSTRAINT IF EXISTS agent_audit_log_confirmation_source_check,
    DROP COLUMN IF EXISTS confirmation_source;

ALTER TABLE chat_sessions
    DROP CONSTRAINT IF EXISTS chat_sessions_auto_confirm_identity_check,
    DROP COLUMN IF EXISTS foreign_content_seen_at,
    DROP COLUMN IF EXISTS auto_confirm_identity;

ALTER TABLE IF EXISTS chat_write_trust NO FORCE ROW LEVEL SECURITY;
DROP TABLE IF EXISTS chat_write_trust;
