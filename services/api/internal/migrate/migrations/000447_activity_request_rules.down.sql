DO $$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
    target regclass;
BEGIN
    FOR target IN
        SELECT polrelid FROM pg_policy
        WHERE polname = 'request_account' AND scoped::regrole = ANY(polroles)
          AND polrelid IN (SELECT oid FROM pg_class WHERE relnamespace = 'public'::regnamespace)
    LOOP
        EXECUTE format('DROP POLICY request_account ON %s', target);
        EXECUTE format('REVOKE ALL ON TABLE %s FROM %I', target, scoped);
    END LOOP;
    DROP FUNCTION public.skadia_visible_activity(uuid);
    EXECUTE format('REVOKE USAGE ON SCHEMA public FROM %I', scoped);
    EXECUTE format('DROP ROLE %I', scoped);
END
$$;
DROP FUNCTION public.skadia_request_policy(regclass, boolean, boolean);

-- Restore only the tables that acquired row security here.
ALTER TABLE public.activity_climb_pro_events DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_developer_apps DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_dive_gases DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_dive_settings DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_edits DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_events DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_hr_data DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_jumps DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_lengths DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_lift_candidates DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_privacy_sections DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_segment_laps DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_sets DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_split_summaries DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_tag_removals DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.activity_time_in_zone DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.recording_groups DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.user_files DISABLE ROW LEVEL SECURITY;
ALTER TABLE public.user_privacy_zones DISABLE ROW LEVEL SECURITY;

CREATE OR REPLACE FUNCTION public.invalidate_fusion_cache() RETURNS trigger AS $$
DECLARE
    affected_user UUID;
BEGIN
    IF TG_OP = 'DELETE' THEN
        affected_user := OLD.user_id;
    ELSE
        affected_user := NEW.user_id;
    END IF;
    UPDATE users
    SET fusion_invalidation_seq = fusion_invalidation_seq + 1,
        fusion_invalidated_at = clock_timestamp()
    WHERE id = affected_user;
    IF TG_OP = 'DELETE' THEN RETURN OLD; ELSE RETURN NEW; END IF;
END;
$$ LANGUAGE plpgsql;
