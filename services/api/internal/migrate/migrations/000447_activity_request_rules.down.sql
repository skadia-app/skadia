DO $rollback$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
    saved record;
BEGIN
    IF to_regclass('public.skadia_previous_request_rls') IS NULL THEN
        RAISE EXCEPTION 'Cannot roll back activity request rules: RLS snapshot is missing';
    END IF;
    LOCK TABLE public.skadia_previous_request_rls IN ACCESS EXCLUSIVE MODE;

    -- The migration registers 46 targets. Check the count as well as policy
    -- coverage so losing both a policy and its snapshot row does not go unnoticed.
    IF (SELECT count(*) FROM public.skadia_previous_request_rls) <> 46 OR EXISTS (
        SELECT 1
        FROM public.skadia_previous_request_rls s
        FULL JOIN (
            SELECT c.relname
            FROM pg_catalog.pg_policy p
            JOIN pg_catalog.pg_class c ON c.oid = p.polrelid
            WHERE c.relnamespace = 'public'::regnamespace
              AND p.polname = 'request_account'
              AND p.polroles = ARRAY[scoped::regrole::oid]
        ) p ON p.relname = s.relation_name
        WHERE s.relation_name IS NULL OR p.relname IS NULL
    ) THEN
        RAISE EXCEPTION 'Cannot roll back activity request rules: RLS snapshot does not match installed policies';
    END IF;

    FOR saved IN
        SELECT relation_name, was_enabled
        FROM public.skadia_previous_request_rls
        ORDER BY relation_name
    LOOP
        EXECUTE format('DROP POLICY request_account ON public.%I', saved.relation_name);
        EXECUTE format('REVOKE ALL ON TABLE public.%I FROM %I', saved.relation_name, scoped);
        EXECUTE format('ALTER TABLE public.%I %s ROW LEVEL SECURITY', saved.relation_name,
                       CASE WHEN saved.was_enabled THEN 'ENABLE' ELSE 'DISABLE' END);
    END LOOP;
    DROP FUNCTION public.skadia_visible_activity(uuid);
    EXECUTE format('REVOKE USAGE ON SCHEMA public FROM %I', scoped);
    EXECUTE format('DROP ROLE %I', scoped);
    DROP FUNCTION public.skadia_request_policy(regclass, boolean, boolean);

    CREATE OR REPLACE FUNCTION public.invalidate_fusion_cache() RETURNS trigger AS $invalidate_fusion_cache$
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
$invalidate_fusion_cache$ LANGUAGE plpgsql;

    DROP TABLE public.skadia_previous_request_rls;
END
$rollback$;
