-- Checks every stored row, compressed ones included, against activities.
DROP TRIGGER activity_truncate ON activities;
DROP TRIGGER activity_id_update ON activities;
DROP TRIGGER activity_rows_delete ON activities;
DROP TRIGGER activity_exists_update ON segment_efforts;
DROP TRIGGER activity_exists_insert ON segment_efforts;
DROP TRIGGER activity_exists_update ON activity_streams;
DROP TRIGGER activity_exists_insert ON activity_streams;
DROP FUNCTION refuse_truncate_of_activities();
DROP FUNCTION refuse_new_activity_id();
DROP FUNCTION delete_rows_of_activities();
DROP FUNCTION require_activity_of_rows();

CREATE OR REPLACE FUNCTION counting_changes_from_activity() RETURNS trigger LANGUAGE plpgsql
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

ALTER TABLE segment_efforts ADD CONSTRAINT segment_efforts_activity_id_fkey
    FOREIGN KEY (activity_id) REFERENCES activities(id) ON DELETE CASCADE;
ALTER TABLE activity_streams ADD CONSTRAINT activity_streams_activity_id_fkey
    FOREIGN KEY (activity_id) REFERENCES activities(id) ON DELETE CASCADE;
