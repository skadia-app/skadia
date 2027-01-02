-- Files that an external access handed over and that an import still needs. The
-- content is stored unpacked. access_id has no foreign key: whether the access
-- still exists is read when it matters, and a cascade would lock these rows in
-- another order than the imports do.
CREATE TABLE agent_files (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    access_id uuid NOT NULL,
    content_hash text NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    format text NOT NULL CHECK (format IN ('fit', 'gpx', 'tcx')),
    size_bytes bigint NOT NULL GENERATED ALWAYS AS (octet_length(content)) STORED,
    content bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    UNIQUE (user_id, access_id, content_hash)
);
-- A content is written once and read once or twice, so packing it costs more than
-- it saves.
ALTER TABLE agent_files ALTER COLUMN content SET STORAGE EXTERNAL;
CREATE INDEX agent_files_expiry ON agent_files (expires_at);
ALTER TABLE agent_files ENABLE ROW LEVEL SECURITY;

-- What an external program imported from another service: one row for each entry
-- there. A row with a target never takes another file. target_id has no foreign
-- key, because a deleted target has to stay known. Everything else about an entry
-- is read from these facts and the target.
CREATE TABLE agent_import_origins (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('recording', 'route')),
    source text NOT NULL CHECK (char_length(source) BETWEEN 1 AND 64),
    external_id text NOT NULL CHECK (char_length(external_id) BETWEEN 1 AND 200),
    access_id uuid NOT NULL,
    accepted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- The accepted file, and for a route the line in it.
    file_hash text NOT NULL CHECK (file_hash ~ '^[0-9a-f]{64}$'),
    line_hash text CHECK (line_hash ~ '^[0-9a-f]{64}$'),
    target_id uuid,
    -- Whether the import created the target, or found it.
    target_own boolean,
    -- Attempts that ended, and the one that runs. An ID is never used again, so
    -- an attempt that was given up cannot change the row later on.
    attempts smallint NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    attempt_id uuid,
    end_reason text CHECK (end_reason IN ('done', 'incomplete', 'deleted', 'similar', 'failed', 'cancelled')),
    end_detail text,
    similar_id uuid,
    notes text[] NOT NULL DEFAULT '{}',
    -- Only as long as the import needs them.
    file_id uuid,
    details jsonb,
    UNIQUE (user_id, kind, source, external_id),
    CONSTRAINT agent_import_origins_target CHECK ((target_id IS NULL) = (target_own IS NULL)),
    CONSTRAINT agent_import_origins_end CHECK (CASE
        WHEN target_own THEN end_reason IS NULL OR end_reason IN ('done', 'incomplete', 'deleted')
        WHEN NOT target_own THEN end_reason IS NULL
        ELSE end_reason IS NULL OR end_reason IN ('deleted', 'similar', 'failed', 'cancelled') END),
    CONSTRAINT agent_import_origins_open CHECK (
        (end_reason IS NULL AND target_own IS NOT false) OR (attempt_id IS NULL AND file_id IS NULL AND details IS NULL))
);
CREATE INDEX agent_import_origins_open_rows ON agent_import_origins (user_id, accepted_at, id)
    WHERE end_reason IS NULL AND target_own IS NOT false;
CREATE INDEX agent_import_origins_file ON agent_import_origins (user_id, file_id) WHERE file_id IS NOT NULL;
ALTER TABLE agent_import_origins ENABLE ROW LEVEL SECURITY;

-- The roles of the tools reach neither table.
INSERT INTO skadia_rules.tool_limit(rel, deny_read) VALUES ('agent_files', true), ('agent_import_origins', true);
-- The timer finds the accounts with work to do.
INSERT INTO skadia_rules.purpose(task, rel, rights) VALUES
    ('jobs', 'agent_files', 'SELECT (user_id)'),
    ('jobs', 'agent_import_origins', 'SELECT (user_id,target_own,end_reason)');
