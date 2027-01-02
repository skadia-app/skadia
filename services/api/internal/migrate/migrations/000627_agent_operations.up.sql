-- The audit slot is the only outcome. Retain the request bytes only while
-- the account can still approve the change.
CREATE TABLE agent_operations (
    audit_id bigint PRIMARY KEY REFERENCES agent_audit_log(id),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    access_id uuid,
    access_name text NOT NULL,
    request_id text NOT NULL,
    fingerprint text NOT NULL,
    read_scopes text[] NOT NULL,
    needs_approval boolean NOT NULL,
    summary text NOT NULL,
    summary_params jsonb,
    expires_at timestamptz NOT NULL,
    request bytea,
    preview jsonb,
    preview_hash text,
    has_request boolean GENERATED ALWAYS AS (request IS NOT NULL) STORED,
    FOREIGN KEY (user_id, access_id) REFERENCES agent_accesses(user_id, id) ON DELETE SET NULL (access_id),
    CHECK ((request IS NULL AND preview IS NULL AND preview_hash IS NULL) OR
           (needs_approval AND access_id IS NOT NULL AND request IS NOT NULL AND preview IS NOT NULL AND preview_hash IS NOT NULL))
);
CREATE INDEX agent_operations_history ON agent_operations (user_id, audit_id DESC);
CREATE INDEX agent_operations_access ON agent_operations (user_id, access_id, audit_id DESC);
CREATE INDEX agent_operations_expiry ON agent_operations (expires_at) WHERE has_request;
ALTER TABLE agent_operations ENABLE ROW LEVEL SECURITY;

-- Also applies when an older process ends the access. The cleanup role
-- can only clear the hash of expired rows, never read the pending payload.
CREATE FUNCTION public.clear_operation_request() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF NEW.access_id IS NULL OR NEW.preview_hash IS NULL OR OLD.expires_at <= statement_timestamp() THEN
        NEW.request := NULL;
        NEW.preview := NULL;
        NEW.preview_hash := NULL;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER clear_operation_request BEFORE UPDATE OF access_id, preview_hash ON agent_operations
FOR EACH ROW EXECUTE FUNCTION public.clear_operation_request();

INSERT INTO skadia_rules.composite_link VALUES
    ('agent_operations', '{user_id,access_id}', 'agent_accesses', '{user_id,id}');
INSERT INTO skadia_rules.tool_limit(rel, deny_read) VALUES ('agent_operations', true);
INSERT INTO skadia_rules.purpose(task, rel, rights, rows_only) VALUES
    ('cleanup', 'agent_operations', 'SELECT (audit_id,expires_at,has_request), UPDATE (preview_hash)', 'expires_at <= statement_timestamp()');
