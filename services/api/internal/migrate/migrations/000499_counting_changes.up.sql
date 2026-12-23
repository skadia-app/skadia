-- Changes of what counts in stored results: the training load curve, segment
-- ranks, heatmap rows and gear totals. Every write path adds its row here in
-- the same transaction, so a refresh is never lost between the commit and the
-- background job that drains the rows of a user.
--
-- Rows are only added, never merged, and have no foreign keys: a change waits
-- for no other transaction's row and cannot deadlock with a delete. The job
-- deletes exactly the rows it has read. segment_ids and gear_ids keep what a
-- deleted activity counted for: its efforts and gear links are gone by the time
-- the job runs.
CREATE TABLE counting_changes (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     uuid        NOT NULL,
    activity_id uuid        NOT NULL,
    segment_ids uuid[]      NOT NULL DEFAULT '{}',
    gear_ids    uuid[]      NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX counting_changes_user ON counting_changes (user_id, id);

COMMENT ON TABLE counting_changes IS
    'activities whose counting changed since the last refresh of stored results; visible to the API only';

-- The API pool connects as the table owner; no other role reads the table.
ALTER TABLE counting_changes ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON counting_changes FROM PUBLIC;

DO $revoke$
DECLARE
    base name;
    reader name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_sql_agent', 'skadia_request']::name[] LOOP
        reader := public.skadia_db_role(base);
        IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = reader) THEN
            EXECUTE format('REVOKE ALL ON counting_changes FROM %I', reader);
        END IF;
    END LOOP;
END
$revoke$;

-- The functions run with the privileges of their owner: requests change
-- activities under a role that must not reach this table. Cascades of a
-- deleted account add nothing. Deletes run with custom plans, which would plan
-- the read of the efforts over all their chunks again for every activity.
CREATE FUNCTION counting_changes_from_activity() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp
    SET plan_cache_mode = force_generic_plan AS $$
DECLARE
    segments uuid[] := '{}';
    gears    uuid[] := '{}';
BEGIN
    IF TG_OP = 'DELETE' THEN
        SELECT COALESCE(array_agg(DISTINCT segment_id), '{}') INTO segments
        FROM segment_efforts WHERE activity_id = OLD.id AND superseded_at IS NULL;
        SELECT COALESCE(array_agg(DISTINCT gear_id), '{}') INTO gears
        FROM activity_gear_assignments WHERE activity_id = OLD.id;
    END IF;
    INSERT INTO counting_changes (user_id, activity_id, segment_ids, gear_ids)
    SELECT id, OLD.id, segments, gears FROM users WHERE id = OLD.user_id;
    RETURN OLD;
END $$;

-- A fusion writes one membership per taken field; collapse them to the source.
CREATE FUNCTION counting_changes_from_fusion() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    INSERT INTO counting_changes (user_id, activity_id)
    SELECT DISTINCT u.id, m.source_id FROM changed_rows m JOIN users u ON u.id = m.user_id;
    RETURN NULL;
END $$;

REVOKE ALL ON FUNCTION counting_changes_from_activity() FROM PUBLIC;
REVOKE ALL ON FUNCTION counting_changes_from_fusion() FROM PUBLIC;

CREATE TRIGGER counting_changes_update AFTER UPDATE ON activities FOR EACH ROW WHEN (
    ROW(OLD.exclude_from_stats, OLD.exclude_from_heatmap, OLD.is_group_secondary,
        OLD.parent_id, OLD.started_at, OLD.timezone)
    IS DISTINCT FROM
    ROW(NEW.exclude_from_stats, NEW.exclude_from_heatmap, NEW.is_group_secondary,
        NEW.parent_id, NEW.started_at, NEW.timezone)
) EXECUTE FUNCTION counting_changes_from_activity();

CREATE TRIGGER counting_changes_delete BEFORE DELETE ON activities
    FOR EACH ROW EXECUTE FUNCTION counting_changes_from_activity();

CREATE TRIGGER counting_changes_insert AFTER INSERT ON activity_fusion_memberships
    REFERENCING NEW TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION counting_changes_from_fusion();

CREATE TRIGGER counting_changes_delete AFTER DELETE ON activity_fusion_memberships
    REFERENCING OLD TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION counting_changes_from_fusion();
