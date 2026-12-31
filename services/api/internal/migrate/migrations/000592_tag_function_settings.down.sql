CREATE OR REPLACE FUNCTION public.sync_system_tag_rename_into_activities_tags() RETURNS trigger
LANGUAGE plpgsql SET search_path = public AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_prev_rename TEXT;
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;

    IF OLD.name IS NOT DISTINCT FROM NEW.name THEN
        RETURN NULL;
    END IF;

    v_prev_rename := COALESCE(current_setting('skadia.tag_rename_in_progress', true), '');
    PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
    BEGIN
        PERFORM 1
        FROM activities
        WHERE user_id = NEW.user_id
          AND OLD.name = ANY(tags)
        ORDER BY id
        FOR NO KEY UPDATE;

        UPDATE activities
        SET tags = CASE
            WHEN NEW.name = ANY(tags) THEN array_remove(tags, OLD.name)
            ELSE array_replace(tags, OLD.name, NEW.name)
        END
        WHERE user_id = NEW.user_id
          AND OLD.name = ANY(tags);
    EXCEPTION WHEN OTHERS THEN
        PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
        RAISE;
    END;
    PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);

    RETURN NULL;
END;
$$;

DO $$
DECLARE
    body text := pg_get_functiondef('public.skadia_materialize_legacy_tag_memberships(uuid,uuid[])'::regprocedure);
    part record;
BEGIN
    FOR part IN SELECT * FROM (VALUES
        ($src$BEGIN
    WITH user_tags AS ($src$, $dst$    v_prev_skip TEXT := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), '');
    v_prev_rename TEXT := COALESCE(current_setting('skadia.tag_rename_in_progress', true), '');
BEGIN
    PERFORM set_config('skadia.skip_system_modifier_tag_sync', 'true', true);
    PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
    WITH user_tags AS ($dst$),
        ($src$    RETURN v_affected_tag_ids;$src$, $dst$    PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
    PERFORM set_config('skadia.skip_system_modifier_tag_sync', v_prev_skip, true);
    RETURN v_affected_tag_ids;$dst$)
    ) AS edits(old_text, new_text) LOOP
        IF strpos(body, part.old_text) = 0 THEN
            RAISE EXCEPTION 'Unexpected definition of the legacy tag memberships';
        END IF;
        body := replace(body, part.old_text, part.new_text);
    END LOOP;
    EXECUTE body;
END
$$;
ALTER FUNCTION public.skadia_materialize_legacy_tag_memberships(uuid, uuid[])
    RESET skadia.skip_system_modifier_tag_sync
    RESET skadia.tag_rename_in_progress;
