-- Photos an import no longer asks about: the user discarded them in the import
-- queue, or Skadia already has a nearly identical one. Only the fingerprint of
-- the file is kept, not the photo, its name or its place.

CREATE TABLE import_ignored_photos (
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    file_hash  text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, file_hash)
);

COMMENT ON TABLE import_ignored_photos IS
    'SHA-256 of photos an import does not queue again; visible to the API only';

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE import_ignored_photos ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON import_ignored_photos FROM PUBLIC;

DO $revoke$
DECLARE
    base name;
    reader name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[] LOOP
        reader := public.skadia_db_role(base);
        IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = reader) THEN
            EXECUTE format('REVOKE ALL ON import_ignored_photos FROM %I', reader);
        END IF;
    END LOOP;
END
$revoke$;
