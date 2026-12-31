-- Names the values of an activity that its owner set by hand (visibility,
-- map display, counting areas and modifier flags). Rules that run by
-- themselves leave them alone.
--
-- Nobody recorded this for the activities stored so far. They carry
-- 'unknown_visibility': such a rule may narrow their visibility but not widen
-- it. The two steps fill them without rewriting the table.
ALTER TABLE public.activities
    ADD COLUMN manual_fields text[] NOT NULL DEFAULT '{unknown_visibility}';
ALTER TABLE public.activities
    ALTER COLUMN manual_fields SET DEFAULT '{}';

-- An exclusion that moves to another main recording stays one set by hand.
CREATE OR REPLACE FUNCTION public.counting_carry_exclusions(p_user uuid, p_primary uuid, p_previous uuid[])
RETURNS void LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    WITH prior AS (
        SELECT exclude_from_totals, exclude_from_load, exclude_from_records,
               exclude_from_segments, exclude_from_places, exclude_from_gear,
               exclude_from_heatmap AND NOT is_virtual AS hide_track, manual_fields
        FROM public.activities
        WHERE user_id = p_user AND id <> p_primary
          AND id = ANY(p_previous)
    ), exclusions AS (
        SELECT bool_or(exclude_from_totals) AS totals, bool_or(exclude_from_load) AS load,
               bool_or(exclude_from_records) AS records, bool_or(exclude_from_segments) AS segments,
               bool_or(exclude_from_places) AS places, bool_or(exclude_from_gear) AS gear,
               bool_or(hide_track) AS heatmap,
               ARRAY(SELECT area.field FROM prior p, LATERAL (VALUES
                         ('exclude_from_totals', p.exclude_from_totals), ('exclude_from_load', p.exclude_from_load),
                         ('exclude_from_records', p.exclude_from_records), ('exclude_from_segments', p.exclude_from_segments),
                         ('exclude_from_places', p.exclude_from_places), ('exclude_from_gear', p.exclude_from_gear),
                         ('exclude_from_heatmap', p.hide_track)) AS area(field, excluded)
                     WHERE area.excluded AND area.field = ANY(p.manual_fields)) AS by_hand
        FROM prior
    )
    UPDATE public.activities a
    SET exclude_from_totals   = a.exclude_from_totals   OR e.totals,
        exclude_from_load     = a.exclude_from_load     OR e.load,
        exclude_from_records  = a.exclude_from_records  OR e.records,
        exclude_from_segments = a.exclude_from_segments OR e.segments,
        exclude_from_places   = a.exclude_from_places   OR e.places,
        exclude_from_gear     = a.exclude_from_gear     OR e.gear,
        exclude_from_heatmap  = a.exclude_from_heatmap  OR e.heatmap,
        manual_fields = ARRAY(SELECT DISTINCT unnest(a.manual_fields || e.by_hand) ORDER BY 1)
    FROM exclusions e
    WHERE a.id = p_primary AND a.user_id = p_user
      AND ((e.totals AND NOT a.exclude_from_totals) OR (e.load AND NOT a.exclude_from_load)
        OR (e.records AND NOT a.exclude_from_records) OR (e.segments AND NOT a.exclude_from_segments)
        OR (e.places AND NOT a.exclude_from_places) OR (e.gear AND NOT a.exclude_from_gear)
        OR (e.heatmap AND NOT a.exclude_from_heatmap) OR NOT a.manual_fields @> e.by_hand);
    IF FOUND THEN
        INSERT INTO public.counting_companion_changes (user_id, activity_id)
        VALUES (p_user, p_primary);
    END IF;
END $$;
