-- The function setting is restored on both normal and exceptional exit.
DO $$
DECLARE
    body text := pg_get_functiondef('public.skadia_resync_system_modifier_tags(uuid[])'::regprocedure);
    part record;
BEGIN
    FOR part IN SELECT * FROM (VALUES
        ($src$    v_prev_skip          TEXT := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), '');
    v_affected_tag_ids$src$, $dst$    v_affected_tag_ids$dst$),
        ($src$    PERFORM set_config('skadia.skip_system_modifier_tag_sync', 'true', true);
    BEGIN
        -- 0. Enforce global lock order:$src$, $dst$        -- 0. Enforce global lock order:$dst$),
        ($src$    EXCEPTION WHEN OTHERS THEN
        PERFORM set_config('skadia.skip_system_modifier_tag_sync', v_prev_skip, true);
        RAISE;
    END;

    PERFORM set_config('skadia.skip_system_modifier_tag_sync', v_prev_skip, true);
    RETURN QUERY SELECT v_junctions_inserted$src$, $dst$    RETURN QUERY SELECT v_junctions_inserted$dst$)
    ) AS edits(old_text, new_text) LOOP
        IF strpos(body, part.old_text) = 0 THEN
            RAISE EXCEPTION 'Unexpected modifier tag sync definition';
        END IF;
        body := replace(body, part.old_text, part.new_text);
    END LOOP;
    EXECUTE body;
END
$$;
ALTER FUNCTION public.skadia_resync_system_modifier_tags(uuid[])
    SET skadia.skip_system_modifier_tag_sync = 'true';
