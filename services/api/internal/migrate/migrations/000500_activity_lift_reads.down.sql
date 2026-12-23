DO $rollback$
DECLARE
    scoped CONSTANT name := public.skadia_db_role('skadia_request');
    scoped_oid CONSTANT oid := scoped::regrole::oid;
    snapshot jsonb;
    target regclass;
    entry jsonb;
    shape jsonb;
    managed_names CONSTANT name[] := ARRAY['request_lift_scope', 'request_lift_read'];
BEGIN
    LOCK TABLE ONLY public.segment_efforts, ONLY public.segments,
               ONLY public.user_enrichment_settings IN ACCESS EXCLUSIVE MODE;
    SELECT pg_catalog.obj_description('public.skadia_activity_lift_refs'::regclass,'pg_class')::jsonb INTO snapshot;
    IF snapshot IS NULL OR jsonb_typeof(snapshot->'columns') <> 'array'
        OR jsonb_typeof(snapshot->'policies') <> 'object' OR NOT snapshot ? 'scope_execute' THEN
        RAISE EXCEPTION 'Cannot roll back lift reads: missing grant snapshot';
    END IF;
    FOREACH target IN ARRAY ARRAY['public.segment_efforts'::regclass,'public.segments'::regclass,'public.user_enrichment_settings'::regclass]
    LOOP
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT jsonb_agg(jsonb_build_array(p.polname,p.polpermissive,p.polcmd::text,
                p.polroles=ARRAY[scoped_oid],pg_get_expr(p.polqual,p.polrelid),pg_get_expr(p.polwithcheck,p.polrelid))
                ORDER BY p.polname) INTO shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid=target AND p.polname=ANY(managed_names);
            RAISE SQLSTATE 'SKLFT' USING MESSAGE='Restore policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SKLFT' THEN NULL;
        END;
        IF shape IS NULL OR snapshot->'policies'->(SELECT relname::text FROM pg_catalog.pg_class WHERE oid=target) IS DISTINCT FROM shape THEN
            RAISE EXCEPTION 'Cannot roll back lift reads: installed policies changed on %',target;
        END IF;
    END LOOP;
    -- Remove dependent policies before their invoker source view. Preserve all
    -- pre-existing grants and policies, including the title-settings boundary.
    FOREACH target IN ARRAY ARRAY['public.segments'::regclass,'public.segment_efforts'::regclass,'public.user_enrichment_settings'::regclass]
    LOOP
        EXECUTE format('DROP POLICY request_lift_scope ON %s',target);
        EXECUTE format('DROP POLICY IF EXISTS request_lift_read ON %s',target);
    END LOOP;
    FOR entry IN SELECT value FROM jsonb_array_elements(snapshot->'columns')
    LOOP
        IF NOT ((entry->>0='public.segment_efforts' AND entry->>1 IN ('id','activity_id','user_id','segment_id'))
            OR (entry->>0='public.segments' AND entry->>1 IN ('id','osm_lift_id'))
            OR (entry->>0='public.user_enrichment_settings' AND entry->>1 IN
                ('enable_lift_detection','enable_lift_detection_osm','enable_lift_detection_heuristic'))) THEN
            RAISE EXCEPTION 'Cannot roll back lift reads: unexpected grant snapshot';
        END IF;
        IF EXISTS (SELECT FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid=(entry->>0)::regclass AND att.attname=entry->>1
              AND a.grantee=scoped_oid AND a.privilege_type='SELECT' AND a.is_grantable) THEN
            RAISE EXCEPTION 'Cannot roll back lift reads: installed column grant changed';
        END IF;
        EXECUTE format('REVOKE SELECT (%I) ON TABLE %s FROM %I',entry->>1,(entry->>0)::regclass,scoped);
    END LOOP;
    IF (snapshot->>'scope_execute')::boolean THEN
        IF EXISTS (SELECT FROM pg_catalog.pg_proc AS p
            CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
            WHERE p.oid='public.skadia_current_user_can_view_access_scope(uuid)'::regprocedure
              AND a.grantee=scoped_oid AND a.privilege_type='EXECUTE' AND a.is_grantable) THEN
            RAISE EXCEPTION 'Cannot roll back lift reads: installed scope function grant changed';
        END IF;
        EXECUTE format('REVOKE EXECUTE ON FUNCTION public.skadia_current_user_can_view_access_scope(uuid) FROM %I',scoped);
    END IF;
    DROP VIEW public.skadia_activity_lift_labels;
    DROP VIEW public.skadia_activity_lift_refs;
    DROP FUNCTION public.skadia_lift_osm_metadata(bigint);
END
$rollback$;
