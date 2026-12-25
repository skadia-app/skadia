-- Loses data: the old table does not know read rights. Afterwards the
-- assistant reads every data area again, also those the user had closed.
ALTER TABLE agent_accesses NO FORCE ROW LEVEL SECURITY;

CREATE TABLE chat_user_preferences (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    chat_expose_document_extracted_data BOOLEAN NOT NULL DEFAULT false,
    chat_write_tools_enabled BOOLEAN NOT NULL DEFAULT false,
    chat_allowed_write_tools JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT chat_user_preferences_allowed_write_tools_array
        CHECK (jsonb_typeof(chat_allowed_write_tools) = 'array')
);

INSERT INTO chat_user_preferences (user_id, chat_expose_document_extracted_data, chat_write_tools_enabled,
                                   chat_allowed_write_tools, created_at, updated_at)
SELECT user_id, read_scopes ? 'documents_text', write_enabled, allowed_write_tools, created_at, updated_at
FROM agent_accesses
WHERE kind = 'assistant';

DO $$
DECLARE
    old_rows bigint;
    new_rows bigint;
BEGIN
    SELECT count(*) INTO new_rows FROM agent_accesses WHERE kind = 'assistant';
    SELECT count(*) INTO old_rows FROM chat_user_preferences;
    IF old_rows <> new_rows THEN
        RAISE EXCEPTION 'copied % of % assistant accesses', old_rows, new_rows;
    END IF;
END
$$;

ALTER TABLE chat_user_preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_user_preferences FORCE ROW LEVEL SECURITY;

DO $$
DECLARE
    readonly_role name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE format('GRANT SELECT ON chat_user_preferences TO %I', readonly_role);
    EXECUTE format('CREATE POLICY cup_read ON chat_user_preferences FOR SELECT TO %I
                        USING (user_id = current_setting(''app.current_user_id'', true)::uuid)', readonly_role);
END
$$;

CREATE POLICY cup_rw ON chat_user_preferences
    FOR ALL TO PUBLIC
    USING (user_id = current_setting('app.current_user_id', true)::uuid)
    WITH CHECK (user_id = current_setting('app.current_user_id', true)::uuid);

DROP TABLE agent_accesses;
