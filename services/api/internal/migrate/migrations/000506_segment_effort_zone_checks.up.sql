-- Efforts to check against the privacy zones of their rider again, one row per
-- segment. Saving a zone only stores the rows, a background job does the rest.
-- segment_id has no foreign key: it would lock segments of other accounts
-- while a zone is saved. The job drops the row of a deleted segment.
CREATE TABLE segment_effort_zone_checks (
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    segment_id   uuid NOT NULL,
    -- Nobody else sees any effort of the account while one of its rows has this.
    hold         boolean NOT NULL,
    -- The marks are up to date, but the stored ranks and counts are not.
    ranks_due    boolean NOT NULL DEFAULT false,
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    attempts     integer NOT NULL DEFAULT 0,
    last_error   text,
    PRIMARY KEY (user_id, segment_id)
);

COMMENT ON TABLE segment_effort_zone_checks IS
    'segment efforts waiting for a check against the privacy zones of their rider; visible to the API only';

CREATE INDEX segment_effort_zone_checks_hold ON segment_effort_zone_checks (user_id) WHERE hold;

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE segment_effort_zone_checks ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON segment_effort_zone_checks FROM PUBLIC;

DO $revoke$
DECLARE
    base name;
    reader name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[] LOOP
        reader := public.skadia_db_role(base);
        IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = reader) THEN
            EXECUTE format('REVOKE ALL ON segment_effort_zone_checks FROM %I', reader);
        END IF;
    END LOOP;
END
$revoke$;
