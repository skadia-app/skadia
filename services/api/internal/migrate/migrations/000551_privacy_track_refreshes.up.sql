-- One request per account. The next change replaces even a failed request.
CREATE TABLE privacy_track_refreshes (
    user_id      uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    attempts     integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error   text
);

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE privacy_track_refreshes ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON privacy_track_refreshes FROM PUBLIC;

DO $revoke$
DECLARE
    base name;
    reader name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[] LOOP
        reader := public.skadia_db_role(base);
        IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = reader) THEN
            EXECUTE format('REVOKE ALL ON privacy_track_refreshes FROM %I', reader);
        END IF;
    END LOOP;
END
$revoke$;
