-- The caller locks the recordings and supplies just the previous primaries
-- (or the standalone recordings before the first automatic choice). Only
-- the automatic trigger runs on behalf of a restricted writer.
CREATE FUNCTION public.counting_carry_exclusions(p_user uuid, p_primary uuid, p_previous uuid[])
RETURNS void LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    WITH prior AS (
        SELECT exclude_from_totals, exclude_from_load, exclude_from_records,
               exclude_from_segments, exclude_from_places, exclude_from_gear,
               exclude_from_heatmap AND NOT is_virtual AS hide_track
        FROM public.activities
        WHERE user_id = p_user AND id <> p_primary
          AND id = ANY(p_previous)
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
    WHERE a.id = p_primary AND a.user_id = p_user
      AND ((e.totals AND NOT a.exclude_from_totals) OR (e.load AND NOT a.exclude_from_load)
        OR (e.records AND NOT a.exclude_from_records) OR (e.segments AND NOT a.exclude_from_segments)
        OR (e.places AND NOT a.exclude_from_places) OR (e.gear AND NOT a.exclude_from_gear)
        OR (e.heatmap AND NOT a.exclude_from_heatmap));
    IF FOUND THEN
        INSERT INTO public.counting_companion_changes (user_id, activity_id)
        VALUES (p_user, p_primary);
    END IF;
END $$;
REVOKE ALL ON FUNCTION public.counting_carry_exclusions(uuid, uuid, uuid[]) FROM PUBLIC;

CREATE OR REPLACE FUNCTION public.counting_on_automatic_primary() RETURNS trigger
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
    IF OLD.primary_activity_id IS NULL THEN
        members := ARRAY(SELECT id FROM public.activities
                         WHERE user_id = NEW.user_id AND id = ANY(members) AND NOT is_group_secondary);
    ELSE
        members := ARRAY[OLD.primary_activity_id];
    END IF;
    PERFORM public.counting_carry_exclusions(NEW.user_id, NEW.primary_activity_id, members);
    RETURN NULL;
END $$;
