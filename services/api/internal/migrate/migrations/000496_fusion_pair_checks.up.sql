-- Pairs of recordings the fusion candidate job has compared. fingerprint
-- identifies everything the result depends on (routes, field counts, start
-- times, threshold), so a pass compares only pairs without a matching row.
--
-- The table starts empty: the first pass after the upgrade compares every pair
-- once. Stored candidates and dismissals stay as they are.
--
-- A pass stores candidates while it is still comparing. announced marks those
-- the user has been told about, so an interrupted pass loses no count. Existing
-- candidates have been announced.
ALTER TABLE fusion_candidates ADD COLUMN announced boolean NOT NULL DEFAULT true;

CREATE TABLE fusion_pair_checks (
    user_id       uuid    NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    activity_id_a uuid    NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    activity_id_b uuid    NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    fingerprint   text    NOT NULL,
    is_candidate  boolean NOT NULL,
    PRIMARY KEY (user_id, activity_id_a, activity_id_b),
    CHECK (activity_id_a < activity_id_b)
);

COMMENT ON TABLE fusion_pair_checks IS
    'pairs of recordings compared for fusion_candidates; visible to the API only';

-- Deleting an activity looks its pairs up from either side.
CREATE INDEX fusion_pair_checks_activity_a ON fusion_pair_checks (activity_id_a);
CREATE INDEX fusion_pair_checks_activity_b ON fusion_pair_checks (activity_id_b);

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE fusion_pair_checks ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON fusion_pair_checks FROM PUBLIC;

DO $revoke$
DECLARE
    base name;
    reader name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[] LOOP
        reader := public.skadia_db_role(base);
        IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = reader) THEN
            EXECUTE format('REVOKE ALL ON fusion_pair_checks FROM %I', reader);
        END IF;
    END LOOP;
END
$revoke$;
