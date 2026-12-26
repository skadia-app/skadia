-- Older refresh workers do not update companion files. Keep this work in
-- its own append-only queue so they cannot acknowledge it. Like counting_changes,
-- a pending write must not acquire foreign key locks during account deletion.
CREATE TABLE public.counting_companion_changes (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     uuid NOT NULL,
    activity_id uuid NOT NULL
);
CREATE INDEX counting_companion_changes_user ON public.counting_companion_changes (user_id, id);
ALTER TABLE public.counting_companion_changes ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON public.counting_companion_changes FROM PUBLIC;
REVOKE ALL ON SEQUENCE public.counting_companion_changes_id_seq FROM PUBLIC;
DO $revoke$
DECLARE
    reader name;
BEGIN
    FOR reader IN
        SELECT rolname FROM pg_catalog.pg_roles
        WHERE rolname IN (public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_sql_agent'),
                          public.skadia_db_role('skadia_request'), public.skadia_db_role('skadia_tiles'))
    LOOP
        EXECUTE format('REVOKE ALL ON public.counting_companion_changes FROM %I', reader);
        EXECUTE format('REVOKE ALL ON SEQUENCE public.counting_companion_changes_id_seq FROM %I', reader);
    END LOOP;
END
$revoke$;

-- A second recording can win the first automatic choice as well as a later
-- one. Carry forward exclusions only on that change. A manual selection
-- uses the chosen recording's settings, and a restore supplies its own.
-- Only the trigger can append work on behalf of a restricted writer. Scope
-- every activity access to the owner of the group that passed the row policy.
CREATE FUNCTION public.counting_on_automatic_primary() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    members uuid[];
BEGIN
    IF TG_RELID <> 'public.recording_groups'::regclass OR TG_OP <> 'UPDATE'
       OR TG_WHEN <> 'AFTER' OR TG_LEVEL <> 'ROW' THEN
        RAISE EXCEPTION 'unexpected primary counting trigger';
    END IF;
    IF NEW.primary_choice <> 'auto' OR current_setting('skadia.restore_counting', true) = 'true' THEN
        RETURN NULL;
    END IF;

    -- The group is already locked. Lock all rows the following group sync
    -- can update, plus a departing primary, in the same order as tag edits.
    members := ARRAY(SELECT activity_id FROM public.recording_group_members WHERE group_id = NEW.id);
    PERFORM 1 FROM public.activities
    WHERE user_id = NEW.user_id
      AND id = ANY(members || ARRAY[OLD.primary_activity_id, NEW.primary_activity_id])
    ORDER BY id FOR NO KEY UPDATE;

    -- Before the first choice, consider the standalone recordings that are
    -- about to become secondary. Later, an old secondary must never bring
    -- back an exclusion the user has since cleared on the primary.
    WITH prior AS (
        SELECT exclude_from_totals, exclude_from_load, exclude_from_records,
               exclude_from_segments, exclude_from_places, exclude_from_gear,
               exclude_from_heatmap AND NOT is_virtual AS hide_track
        FROM public.activities
        WHERE user_id = NEW.user_id AND id <> NEW.primary_activity_id
          AND (id = OLD.primary_activity_id
               OR (OLD.primary_activity_id IS NULL AND id = ANY(members) AND NOT is_group_secondary))
    ), exclusions AS (
        SELECT bool_or(exclude_from_totals) AS totals, bool_or(exclude_from_load) AS load,
               bool_or(exclude_from_records) AS records, bool_or(exclude_from_segments) AS segments,
               bool_or(exclude_from_places) AS places, bool_or(exclude_from_gear) AS gear,
               bool_or(hide_track) AS heatmap
        FROM prior
    )
    UPDATE public.activities a
    SET exclude_from_totals   = a.exclude_from_totals   OR e.totals,
        exclude_from_load     = a.exclude_from_load     OR e.load,
        exclude_from_records  = a.exclude_from_records  OR e.records,
        exclude_from_segments = a.exclude_from_segments OR e.segments,
        exclude_from_places   = a.exclude_from_places   OR e.places,
        exclude_from_gear     = a.exclude_from_gear     OR e.gear,
        exclude_from_heatmap  = a.exclude_from_heatmap  OR e.heatmap
    FROM exclusions e
    WHERE a.id = NEW.primary_activity_id AND a.user_id = NEW.user_id
      AND ((e.totals AND NOT a.exclude_from_totals) OR (e.load AND NOT a.exclude_from_load)
        OR (e.records AND NOT a.exclude_from_records) OR (e.segments AND NOT a.exclude_from_segments)
        OR (e.places AND NOT a.exclude_from_places) OR (e.gear AND NOT a.exclude_from_gear)
        OR (e.heatmap AND NOT a.exclude_from_heatmap));
    IF FOUND THEN
        INSERT INTO public.counting_companion_changes (user_id, activity_id)
        VALUES (NEW.user_id, NEW.primary_activity_id);
    END IF;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION public.counting_on_automatic_primary() FROM PUBLIC;

-- Runs before trg_group_primary_sync changes which members are secondary.
CREATE TRIGGER counting_on_automatic_primary AFTER UPDATE OF primary_activity_id ON public.recording_groups
    FOR EACH ROW WHEN (NEW.primary_activity_id IS NOT NULL AND NEW.primary_activity_id IS DISTINCT FROM OLD.primary_activity_id)
    EXECUTE FUNCTION public.counting_on_automatic_primary();
