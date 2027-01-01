-- Accesses for programs outside of Skadia. Each has a name, its own read
-- rights and its own API key. Such a key opens nothing but the access.

ALTER TABLE agent_accesses
    ADD COLUMN name TEXT,
    DROP CONSTRAINT agent_accesses_kind_known,
    ADD CONSTRAINT agent_accesses_kind_known CHECK (kind IN ('assistant', 'external')),
    -- The rule of the name of an API key. The key carries the same name.
    ADD CONSTRAINT agent_accesses_name_by_kind CHECK (
        CASE kind
            WHEN 'external' THEN name IS NOT NULL AND name = trim(name) AND char_length(name) BETWEEN 1 AND 100
            ELSE name IS NULL
        END),
    ADD CONSTRAINT agent_accesses_account_id_key UNIQUE (user_id, id);

ALTER TABLE user_api_keys
    ADD COLUMN access_id UUID,
    ADD CONSTRAINT user_api_keys_access_fkey FOREIGN KEY (user_id, access_id)
        REFERENCES agent_accesses (user_id, id) ON DELETE CASCADE,
    -- The key of an access has this one scope, and no other key has it.
    ADD CONSTRAINT user_api_keys_access_scope CHECK (
        CASE WHEN access_id IS NULL THEN NOT scopes @> ARRAY['agent:access'] ELSE scopes = ARRAY['agent:access'] END);

CREATE UNIQUE INDEX user_api_keys_one_per_access ON user_api_keys (access_id)
    WHERE access_id IS NOT NULL AND revoked_at IS NULL;

INSERT INTO skadia_rules.composite_link VALUES
    ('user_api_keys', '{user_id,access_id}', 'agent_accesses', '{user_id,id}');
