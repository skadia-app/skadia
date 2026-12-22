DO $rollback$
DECLARE
    scoped CONSTANT name := public.skadia_db_role('skadia_request');
    scoped_oid CONSTANT oid := scoped::regrole::oid;
    saved record;
    target regclass;
    installed_shape text;
    saved_shape text;
    managed_names CONSTANT name[] := ARRAY['request_best_effort_account', 'request_best_effort_read',
                                           'request_best_effort_insert', 'request_best_effort_delete'];
    policy_name name;
BEGIN
    LOCK TABLE ONLY public.best_efforts, ONLY public.best_effort_exclusions IN ACCESS EXCLUSIVE MODE;
    IF (SELECT count(*) FROM public.skadia_previous_request_rls
        WHERE relation_name IN ('best_efforts', 'best_effort_exclusions')) <> 2 OR
       (SELECT count(*) FROM pg_catalog.pg_policy
        WHERE polrelid IN ('public.best_efforts'::regclass, 'public.best_effort_exclusions'::regclass)
          AND polname = 'request_best_effort_account' AND NOT polpermissive
          AND polroles = ARRAY[scoped_oid]) <> 2 THEN
        RAISE EXCEPTION 'Cannot roll back best effort request rules: RLS snapshot does not match installed policies';
    END IF;

    FOREACH target IN ARRAY ARRAY['public.best_efforts'::regclass, 'public.best_effort_exclusions'::regclass]
    LOOP
        SELECT pg_catalog.obj_description(oid, 'pg_policy') INTO STRICT saved_shape
        FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = 'request_best_effort_account';
        -- Deparse with a canonical search path and restore the caller's GUC.
        -- The signature is independent of the database's role/object OIDs.
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT jsonb_agg(jsonb_build_array(
                p.polname, p.polpermissive, p.polcmd::text, p.polroles = ARRAY[scoped_oid],
                pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)
            ) ORDER BY p.polname)::text INTO installed_shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
            RAISE SQLSTATE 'SK453' USING MESSAGE = 'Restore policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SK453' THEN
            NULL;
        END;
        IF saved_shape IS DISTINCT FROM ('Skadia scoped best effort policies: ' || installed_shape) THEN
            RAISE EXCEPTION 'Cannot roll back best effort request rules: policy definitions changed on %', target;
        END IF;
    END LOOP;

    -- Upgrade refuses an already existing direct grant of any of these
    -- privileges. Column grants and grants to other roles are untouched.
    EXECUTE format('REVOKE SELECT ON TABLE public.best_efforts FROM %I', scoped);
    EXECUTE format('REVOKE SELECT, INSERT, DELETE ON TABLE public.best_effort_exclusions FROM %I', scoped);
    FOR saved IN
        SELECT relation_name, was_enabled FROM public.skadia_previous_request_rls
        WHERE relation_name IN ('best_efforts', 'best_effort_exclusions')
        ORDER BY relation_name
    LOOP
        FOREACH policy_name IN ARRAY managed_names
        LOOP
            EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', policy_name, saved.relation_name);
        END LOOP;
        EXECUTE format('ALTER TABLE public.%I %s ROW LEVEL SECURITY', saved.relation_name,
                       CASE WHEN saved.was_enabled THEN 'ENABLE' ELSE 'DISABLE' END);
    END LOOP;
    DELETE FROM public.skadia_previous_request_rls
    WHERE relation_name IN ('best_efforts', 'best_effort_exclusions');
END
$rollback$;
