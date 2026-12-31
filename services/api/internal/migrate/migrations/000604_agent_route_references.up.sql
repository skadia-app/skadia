-- What the assistant hands out for a short time: references to places and
-- route previews. The payload is only for the account it was handed to.
CREATE TABLE agent_route_references (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('place', 'preview')),
    format_version smallint NOT NULL CHECK (format_version > 0),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > issued_at),
    payload bytea NOT NULL,
    payload_bytes integer NOT NULL CHECK (payload_bytes = octet_length(payload))
);
CREATE INDEX idx_agent_route_references_account ON agent_route_references (user_id, kind, issued_at, id);
CREATE INDEX idx_agent_route_references_order ON agent_route_references (kind, issued_at, id);
CREATE INDEX idx_agent_route_references_expiry ON agent_route_references (expires_at);
ALTER TABLE agent_route_references ENABLE ROW LEVEL SECURITY;

-- The roles of the tools reach the table only through the account.
INSERT INTO skadia_rules.tool_limit(rel, deny_read) VALUES ('agent_route_references', true);
-- Making room and removing what has expired needs no payload and no account.
INSERT INTO skadia_rules.purpose(task, rel, rights, locks) VALUES
    ('cleanup', 'agent_route_references', 'SELECT (id,kind,issued_at,expires_at,payload_bytes), DELETE', true);
