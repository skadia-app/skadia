-- Confirmations to publish or share a segment despite a privacy zone move
-- from columns of the segment to a table of their own. Existing confirmations
-- are not carried over: the owner is asked again the next time.

CREATE TABLE segment_zone_confirmations (
    segment_id         uuid PRIMARY KEY REFERENCES segments(id) ON DELETE CASCADE,
    segment_version_id uuid NOT NULL REFERENCES segment_versions(id) ON DELETE CASCADE,
    confirmed_by       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    confirmed_at       timestamptz NOT NULL DEFAULT now()
);

COMMENT ON TABLE segment_zone_confirmations IS
    'last confirmation to publish or share a segment that touches a privacy zone of its owner; visible to the API only';

CREATE INDEX segment_zone_confirmations_version ON segment_zone_confirmations (segment_version_id);
CREATE INDEX segment_zone_confirmations_confirmed_by ON segment_zone_confirmations (confirmed_by);

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE segment_zone_confirmations ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON segment_zone_confirmations FROM PUBLIC;

DO $revoke$
DECLARE
    base name;
    reader name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[] LOOP
        reader := public.skadia_db_role(base);
        IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = reader) THEN
            EXECUTE format('REVOKE ALL ON segment_zone_confirmations FROM %I', reader);
        END IF;
    END LOOP;
END
$revoke$;

DROP INDEX IF EXISTS idx_segments_source_activity_publish_confirmation;
DROP INDEX IF EXISTS idx_segments_source_activity_publish_confirmation_version;

ALTER TABLE segments
    DROP COLUMN IF EXISTS source_activity_publish_confirmed_segment_version_id,
    DROP COLUMN IF EXISTS source_activity_publish_confirmed_by,
    DROP COLUMN IF EXISTS source_activity_publish_confirmed_at;
