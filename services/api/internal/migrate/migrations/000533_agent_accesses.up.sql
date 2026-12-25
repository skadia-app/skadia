-- Rights of every access an agent has to a user's data. The assistant is the
-- only kind so far. The settings of chat_user_preferences move here; reading
-- was not limited before, so every existing user keeps all data areas.

-- A forced policy hides all rows from an owner without superuser rights. The
-- copy would then be empty and the drop below would lose the settings.
ALTER TABLE chat_user_preferences NO FORCE ROW LEVEL SECURITY;

CREATE TABLE agent_accesses (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CONSTRAINT agent_accesses_kind_known CHECK (kind IN ('assistant')),
    -- No default: every writer has to say what is readable.
    read_scopes JSONB NOT NULL
        CONSTRAINT agent_accesses_read_scopes_array CHECK (jsonb_typeof(read_scopes) = 'array'),
    write_enabled BOOLEAN NOT NULL DEFAULT false,
    allowed_write_tools JSONB NOT NULL DEFAULT '[]'::jsonb
        CONSTRAINT agent_accesses_allowed_write_tools_array CHECK (jsonb_typeof(allowed_write_tools) = 'array'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX agent_accesses_one_assistant ON agent_accesses (user_id) WHERE kind = 'assistant';

INSERT INTO agent_accesses (user_id, kind, read_scopes, write_enabled, allowed_write_tools, created_at, updated_at)
SELECT user_id, 'assistant',
       '["activities", "health", "gear", "documents", "photos", "planning", "routes", "tags", "sql"]'::jsonb
           || CASE WHEN chat_expose_document_extracted_data THEN '["documents_text"]'::jsonb ELSE '[]'::jsonb END,
       chat_write_tools_enabled, chat_allowed_write_tools, created_at, updated_at
FROM chat_user_preferences;

DO $$
DECLARE
    old_rows bigint;
    new_rows bigint;
BEGIN
    SELECT count(*) INTO old_rows FROM chat_user_preferences;
    SELECT count(*) INTO new_rows FROM agent_accesses;
    IF old_rows <> new_rows THEN
        RAISE EXCEPTION 'copied % of % chat settings', new_rows, old_rows;
    END IF;
END
$$;

ALTER TABLE agent_accesses ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_accesses FORCE ROW LEVEL SECURITY;

CREATE POLICY agent_accesses_owner ON agent_accesses
    FOR ALL TO PUBLIC
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

DROP TABLE chat_user_preferences;
