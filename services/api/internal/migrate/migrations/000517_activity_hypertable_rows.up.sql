-- activity_streams and segment_efforts are hypertables. TimescaleDB repeats a
-- foreign key of a hypertable on every chunk, so deleting one activity ran one
-- internal DELETE per chunk of both tables, planned anew each time. With years of
-- recordings that is hundreds of statements for each activity, which made removing
-- an account with many activities very slow.
--
-- Triggers replace the two foreign keys on activities. They run once per
-- statement, however many activities and chunks there are:
--   * deleting activities deletes their rows in both tables;
--   * rows for an activity that does not exist are refused with the error of
--     the former foreign key. The check locks the activity like a foreign key
--     does, so a delete waits for an uncommitted insert and then sees its rows,
--     and an insert waits for an uncommitted delete and is then refused.
-- The wait of the delete relies on READ COMMITTED: under a stricter level the
-- delete would not see the rows it waited for and leave them behind, so it is
-- refused there. TRUNCATE of activities is refused as well, it fires no delete.
--
-- Dropping the constraints locks both tables with all chunks, and activities.
-- It changes the catalog only and reads no rows.
ALTER TABLE activity_streams DROP CONSTRAINT activity_streams_activity_id_fkey;
ALTER TABLE segment_efforts DROP CONSTRAINT segment_efforts_activity_id_fkey;

-- The functions run with the privileges of their owner, as a foreign key does:
-- requests change activities under a role that cannot write the two tables.
-- The argument names the table: the trigger of a row runs on its chunk.
CREATE FUNCTION require_activity_of_rows() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    wanted  uuid[];
    held    uuid[];
    missing uuid;
BEGIN
    IF TG_LEVEL = 'ROW' THEN
        wanted := ARRAY[NEW.activity_id];
    ELSE
        SELECT array_agg(DISTINCT activity_id) INTO wanted FROM changed_rows;
    END IF;
    SELECT COALESCE(array_agg(id), '{}') INTO held
    FROM (SELECT id FROM activities WHERE id = ANY(wanted) ORDER BY id FOR KEY SHARE) locked;
    SELECT id INTO missing FROM unnest(wanted) AS w(id) WHERE id <> ALL(held) LIMIT 1;
    IF FOUND THEN
        RAISE foreign_key_violation USING
            MESSAGE = format('insert or update on table "%s" names an activity that does not exist', TG_ARGV[0]),
            DETAIL = format('Key (activity_id)=(%s) is not present in table "activities".', missing),
            SCHEMA = 'public', TABLE = TG_ARGV[0], COLUMN = 'activity_id',
            CONSTRAINT = TG_ARGV[0] || '_activity_id_fkey';
    END IF;
    RETURN NULL;
END $$;

-- The custom plan matters: with the IDs known to the planner, TimescaleDB
-- removes the compressed batches of these activities as a whole. A generic plan
-- decompresses nearly every compressed chunk.
--
-- The segments whose efforts counted are due for new ranks and counts. Deletes
-- that come from a deleted account record nothing.
CREATE FUNCTION delete_rows_of_activities() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp
    SET plan_cache_mode = force_custom_plan AS $$
DECLARE
    ids uuid[];
BEGIN
    SELECT array_agg(id) INTO ids FROM changed_rows;
    IF ids IS NULL THEN
        RETURN NULL;
    END IF;
    IF current_setting('transaction_isolation') IN ('repeatable read', 'serializable') THEN
        RAISE feature_not_supported USING
            MESSAGE = 'activities can only be deleted in a READ COMMITTED transaction',
            DETAIL = 'Rows that were stored since the start of this transaction would stay without their activity.';
    END IF;
    DELETE FROM activity_streams WHERE activity_id = ANY(ids);
    WITH gone AS (
        DELETE FROM segment_efforts WHERE activity_id = ANY(ids)
        RETURNING activity_id, segment_id, superseded_at
    )
    INSERT INTO counting_changes (user_id, activity_id, segment_ids)
    SELECT u.id, a.id, array_agg(DISTINCT gone.segment_id)
    FROM gone
    JOIN changed_rows a ON a.id = gone.activity_id
    JOIN users u ON u.id = a.user_id
    WHERE gone.superseded_at IS NULL
    GROUP BY u.id, a.id;
    RETURN NULL;
END $$;

CREATE FUNCTION refuse_new_activity_id() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE foreign_key_violation USING
        MESSAGE = 'the ID of an activity cannot change',
        DETAIL = 'Rows in activity_streams and segment_efforts name the activity by its ID.';
END $$;

CREATE FUNCTION refuse_truncate_of_activities() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE feature_not_supported USING
        MESSAGE = 'activities cannot be truncated',
        DETAIL = 'Rows in activity_streams and segment_efforts would stay without their activity.',
        HINT = 'Use DELETE.';
END $$;

REVOKE ALL ON FUNCTION require_activity_of_rows() FROM PUBLIC;
REVOKE ALL ON FUNCTION delete_rows_of_activities() FROM PUBLIC;
REVOKE ALL ON FUNCTION refuse_new_activity_id() FROM PUBLIC;
REVOKE ALL ON FUNCTION refuse_truncate_of_activities() FROM PUBLIC;

CREATE TRIGGER activity_exists_insert AFTER INSERT ON activity_streams
    REFERENCING NEW TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION require_activity_of_rows('activity_streams');
CREATE TRIGGER activity_exists_update AFTER UPDATE OF activity_id ON activity_streams
    FOR EACH ROW WHEN (OLD.activity_id IS DISTINCT FROM NEW.activity_id)
    EXECUTE FUNCTION require_activity_of_rows('activity_streams');
CREATE TRIGGER activity_exists_insert AFTER INSERT ON segment_efforts
    REFERENCING NEW TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION require_activity_of_rows('segment_efforts');
CREATE TRIGGER activity_exists_update AFTER UPDATE OF activity_id ON segment_efforts
    FOR EACH ROW WHEN (OLD.activity_id IS DISTINCT FROM NEW.activity_id)
    EXECUTE FUNCTION require_activity_of_rows('segment_efforts');

CREATE TRIGGER activity_rows_delete AFTER DELETE ON activities
    REFERENCING OLD TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION delete_rows_of_activities();
CREATE TRIGGER activity_id_update AFTER UPDATE OF id ON activities
    FOR EACH ROW WHEN (OLD.id IS DISTINCT FROM NEW.id)
    EXECUTE FUNCTION refuse_new_activity_id();
CREATE TRIGGER activity_truncate BEFORE TRUNCATE ON activities
    FOR EACH STATEMENT EXECUTE FUNCTION refuse_truncate_of_activities();

-- Per deleted activity only its gear is left to look up, which its assignments
-- no longer tell once the statement ends. The segments are recorded above, in a
-- row of their own.
CREATE OR REPLACE FUNCTION counting_changes_from_activity() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp
    SET plan_cache_mode = force_generic_plan AS $$
DECLARE
    gears uuid[] := '{}';
BEGIN
    IF TG_OP = 'DELETE' THEN
        SELECT COALESCE(array_agg(DISTINCT gear_id), '{}') INTO gears
        FROM activity_gear_assignments WHERE activity_id = OLD.id;
    END IF;
    INSERT INTO counting_changes (user_id, activity_id, gear_ids)
    SELECT id, OLD.id, gears FROM users WHERE id = OLD.user_id;
    RETURN OLD;
END $$;
