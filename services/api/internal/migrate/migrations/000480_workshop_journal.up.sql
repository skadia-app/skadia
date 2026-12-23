-- Request IDs and operation IDs are scoped to one account. Restore can
-- therefore retain ordering and audit links without sharing a namespace.
CREATE TABLE workshop_requests (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    id uuid NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    operation_count integer NOT NULL CHECK (operation_count > 0),
    body_hash text,
    digest text,
    result jsonb,
    PRIMARY KEY (user_id,id),
    CHECK ((body_hash IS NULL AND digest IS NULL AND result IS NULL) OR
           (body_hash IS NOT NULL AND digest IS NOT NULL AND result IS NOT NULL AND
            body_hash ~ '^[0-9a-f]{64}$' AND digest ~ '^[0-9a-f]{64}$'))
);

CREATE TABLE workshop_operations (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    id uuid NOT NULL,
    request_id uuid NOT NULL,
    sequence bigint NOT NULL CHECK (sequence > 0),
    effective_at timestamptz NOT NULL,
    -- Preserve sub-microsecond precision through timestamp round trips.
    extra_ns smallint NOT NULL DEFAULT 0 CHECK (extra_ns BETWEEN 0 AND 999),
    kind text NOT NULL CHECK (kind <> ''),
    version integer NOT NULL CHECK (version > 0),
    source text NOT NULL CHECK (source <> ''),
    target_kind text NOT NULL CHECK (target_kind <> ''),
    target_id uuid NOT NULL,
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload)='object'),
    supersedes uuid,
    before_id uuid,
    PRIMARY KEY (user_id,id),
    UNIQUE (user_id,sequence),
    UNIQUE (user_id,supersedes),
    FOREIGN KEY (user_id,request_id) REFERENCES workshop_requests(user_id,id),
    FOREIGN KEY (user_id,supersedes) REFERENCES workshop_operations(user_id,id),
    FOREIGN KEY (user_id,before_id) REFERENCES workshop_operations(user_id,id)
);
CREATE INDEX workshop_request_operations ON workshop_operations(user_id,request_id);
-- Supports the before_id reference check when operations are deleted.
CREATE INDEX workshop_before_operations ON workshop_operations(user_id,before_id) WHERE before_id IS NOT NULL;

ALTER TABLE workshop_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_requests
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);
ALTER TABLE workshop_operations ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_operations
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);
