-- Caller visibility is evaluated before optional label enrichment. The UUID
-- reference has no FK: match its activity and account again when joining it.
CREATE VIEW public.skadia_activity_lift_refs
WITH (security_invoker = true, security_barrier = true) AS
SELECT c.id AS candidate_id, c.activity_id, a.user_id, c.segment_effort_id
FROM public.activity_lift_candidates AS c
JOIN public.activities AS a ON a.id = c.activity_id
WHERE a.id = NULLIF(pg_catalog.current_setting('skadia.activity_detail_id', true), '')::uuid
  AND a.user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid;

-- A quoted function body resolves the replaceable OSM table at execution,
-- unlike a view dependency which would prevent the supported DROP/RENAME.
-- This public catalog lookup returns no geometry or account data.
CREATE FUNCTION public.skadia_lift_osm_metadata(lift_id bigint)
RETURNS TABLE (osm_name text, osm_aerialway text)
LANGUAGE plpgsql STABLE STRICT SECURITY DEFINER
SET search_path = pg_catalog
AS $lookup$
BEGIN
    -- Do not silently bypass a locally protected catalog as its owner.
    IF EXISTS (
        SELECT FROM pg_catalog.pg_class AS c
        WHERE c.oid = pg_catalog.to_regclass('public.osm_lifts')
          AND (c.relrowsecurity OR c.relforcerowsecurity OR EXISTS (
              SELECT FROM pg_catalog.pg_policy AS p WHERE p.polrelid = c.oid
          ))
    ) THEN
        RAISE EXCEPTION 'Cannot read lift labels: osm_lifts has local row security rules'
            USING ERRCODE = '0A000';
    END IF;
    RETURN QUERY SELECT l.name, l.aerialway
    FROM public.osm_lifts AS l WHERE l.osm_id = lift_id
    ORDER BY (l.name IS NULL), (l.aerialway IS NULL), public.ST_Length(l.geom) DESC,
             COALESCE(l.source_region, '')
    LIMIT 1;
END
$lookup$;

CREATE VIEW public.skadia_activity_lift_labels
WITH (security_invoker = true, security_barrier = true) AS
SELECT r.candidate_id, label.osm_name, label.osm_aerialway
FROM public.skadia_activity_lift_refs AS r
-- The hypertable key also includes its timestamp. A legacy UUID alone can
-- match several visible rows; never duplicate the candidate or guess a label.
LEFT JOIN LATERAL (
    SELECT (array_agg(e.segment_id))[1] AS segment_id
    FROM public.segment_efforts AS e
    WHERE e.id = r.segment_effort_id AND e.activity_id = r.activity_id AND e.user_id = r.user_id
    HAVING count(*) = 1
) AS e ON true
LEFT JOIN public.segments AS s ON s.id = e.segment_id
LEFT JOIN LATERAL public.skadia_lift_osm_metadata(s.osm_lift_id) AS label ON true;

DO $install$
DECLARE
    scoped CONSTANT name := public.skadia_db_role('skadia_request');
    scoped_oid CONSTANT oid := scoped::regrole::oid;
    target regclass;
    entry record;
    col name;
    predicate text;
    had_policy boolean;
    shape jsonb;
    snapshot jsonb := jsonb_build_object('columns', '[]'::jsonb, 'policies', '{}'::jsonb);
    managed_names CONSTANT name[] := ARRAY['request_lift_scope', 'request_lift_read'];
BEGIN
    LOCK TABLE ONLY public.segment_efforts, ONLY public.segments,
               ONLY public.user_enrichment_settings IN ACCESS EXCLUSIVE MODE;
    LOCK TABLE ONLY public.osm_lifts IN ACCESS SHARE MODE;
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE oid = scoped_oid
        AND NOT (rolcanlogin OR rolsuper OR rolbypassrls)) THEN
        RAISE EXCEPTION 'Cannot scope lift reads: incompatible request role';
    END IF;
    IF EXISTS (SELECT FROM pg_catalog.pg_class AS c WHERE c.oid = 'public.osm_lifts'::regclass
        AND (c.relrowsecurity OR c.relforcerowsecurity OR EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p WHERE p.polrelid = c.oid))) THEN
        RAISE EXCEPTION 'Cannot scope lift reads: osm_lifts has local row security rules'
            USING ERRCODE = '0A000';
    END IF;

    IF EXISTS (SELECT FROM pg_catalog.pg_class WHERE oid='public.user_enrichment_settings'::regclass
        AND (NOT relrowsecurity OR pg_catalog.pg_has_role(scoped_oid,relowner,'USAGE'))) THEN
        RAISE EXCEPTION 'Cannot scope lift reads: incompatible settings row security';
    END IF;

    FOREACH target IN ARRAY ARRAY['public.segment_efforts'::regclass, 'public.segments'::regclass, 'public.user_enrichment_settings'::regclass]
    LOOP
        -- All three relations already have RLS. Never reactivate dormant policies.
        IF EXISTS (SELECT FROM pg_catalog.pg_class WHERE oid = target
            AND (NOT relrowsecurity OR pg_catalog.pg_has_role(scoped_oid, relowner, 'USAGE')))
            OR pg_catalog.has_table_privilege(scoped_oid, target, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,MAINTAIN') THEN
            RAISE EXCEPTION 'Cannot scope lift reads: incompatible request rights or row security on %', target;
        END IF;
        IF EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = ANY(managed_names)) THEN
            RAISE EXCEPTION 'Cannot scope lift reads: conflicting policy name on %', target;
        END IF;
        SELECT EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polcmd IN ('*', 'r')
            AND EXISTS (SELECT FROM unnest(p.polroles) AS applies(role_oid)
                WHERE CASE WHEN role_oid = 0 THEN true ELSE pg_catalog.pg_has_role(scoped_oid, role_oid, 'USAGE') END)
        ) INTO had_policy;
        -- The segment rule names the activity again although the effort rule
        -- already checks it: only the index on activity_id finds these efforts,
        -- the indexes on segment_id leave out lift efforts.
        predicate := CASE WHEN target = 'public.segment_efforts'::regclass THEN $effort$
            user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
            AND EXISTS (SELECT FROM public.skadia_activity_lift_refs AS r
                WHERE r.segment_effort_id = segment_efforts.id
                  AND r.activity_id = segment_efforts.activity_id AND r.user_id = segment_efforts.user_id)
        $effort$ WHEN target = 'public.segments'::regclass THEN $segment$
            EXISTS (SELECT FROM public.segment_efforts AS e
                WHERE e.activity_id = NULLIF(pg_catalog.current_setting('skadia.activity_detail_id', true), '')::uuid
                  AND e.segment_id = segments.id)
            AND (visibility = 'public'
                 OR created_by = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
                 OR (visibility = 'shared' AND access_scope_id IS NOT NULL
                     AND public.skadia_current_user_can_view_access_scope(access_scope_id)))
        $segment$ ELSE $settings$
            user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
        $settings$ END;
        EXECUTE format('CREATE POLICY request_lift_scope ON %s AS RESTRICTIVE FOR SELECT TO %I USING (%s)',
                       target, scoped, predicate);
        -- Existing applicable policies keep their exact meaning, including a
        -- restrictive-only default deny. Add no alternate OR around them.
        -- Settings already have title-column access. Their absence of an
        -- applicable policy is a pre-existing deny, never a new read grant.
        IF NOT had_policy AND target <> 'public.user_enrichment_settings'::regclass THEN
            EXECUTE format('CREATE POLICY request_lift_read ON %s FOR SELECT TO %I USING (true)', target, scoped);
        END IF;
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT jsonb_agg(jsonb_build_array(p.polname, p.polpermissive, p.polcmd::text,
                p.polroles = ARRAY[scoped_oid], pg_get_expr(p.polqual,p.polrelid), pg_get_expr(p.polwithcheck,p.polrelid))
                ORDER BY p.polname) INTO shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
            RAISE SQLSTATE 'SKLFT' USING MESSAGE = 'Restore policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SKLFT' THEN NULL;
        END;
        snapshot := jsonb_set(snapshot, ARRAY['policies', (SELECT relname::text FROM pg_catalog.pg_class WHERE oid=target)], shape);
    END LOOP;

    FOR entry IN SELECT * FROM (VALUES
        ('public.segment_efforts', ARRAY['id','activity_id','user_id','segment_id']::name[]),
        ('public.segments', ARRAY['id','osm_lift_id']::name[]),
        ('public.user_enrichment_settings', ARRAY['enable_lift_detection','enable_lift_detection_osm','enable_lift_detection_heuristic']::name[])
    ) AS allowed(relation_name, columns)
    LOOP
        target := entry.relation_name::regclass;
        FOREACH col IN ARRAY entry.columns
        LOOP
            IF NOT pg_catalog.has_column_privilege(scoped_oid, target, col, 'SELECT') THEN
                EXECUTE format('GRANT SELECT (%I) ON TABLE %s TO %I', col, target, scoped);
                snapshot := jsonb_set(snapshot, '{columns}', snapshot->'columns' || jsonb_build_array(jsonb_build_array(entry.relation_name,col)));
            END IF;
        END LOOP;
    END LOOP;
    snapshot := snapshot || jsonb_build_object('scope_execute', NOT pg_catalog.has_function_privilege(
        scoped_oid, 'public.skadia_current_user_can_view_access_scope(uuid)', 'EXECUTE'));
    IF (snapshot->>'scope_execute')::boolean THEN
        EXECUTE format('GRANT EXECUTE ON FUNCTION public.skadia_current_user_can_view_access_scope(uuid) TO %I', scoped);
    END IF;

    -- New objects must not inherit broad installation default grants.
    REVOKE ALL ON TABLE public.skadia_activity_lift_refs, public.skadia_activity_lift_labels FROM PUBLIC;
    FOR entry IN SELECT DISTINCT c.oid::regclass AS target, a.grantee::regrole AS grantee
        FROM pg_catalog.pg_class AS c CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS a
        WHERE c.oid IN ('public.skadia_activity_lift_refs'::regclass,'public.skadia_activity_lift_labels'::regclass)
          AND a.grantee <> c.relowner AND a.grantee <> 0
    LOOP
        EXECUTE format('REVOKE ALL ON TABLE %s FROM %s',entry.target,entry.grantee);
    END LOOP;
    REVOKE ALL ON FUNCTION public.skadia_lift_osm_metadata(bigint) FROM PUBLIC;
    FOR entry IN SELECT DISTINCT a.grantee::regrole AS grantee FROM pg_catalog.pg_proc AS p
        CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
        WHERE p.oid='public.skadia_lift_osm_metadata(bigint)'::regprocedure AND a.grantee<>p.proowner AND a.grantee<>0
    LOOP
        EXECUTE format('REVOKE ALL ON FUNCTION public.skadia_lift_osm_metadata(bigint) FROM %s',entry.grantee);
    END LOOP;
    EXECUTE format('GRANT SELECT ON TABLE public.skadia_activity_lift_refs, public.skadia_activity_lift_labels TO %I',scoped);
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.skadia_lift_osm_metadata(bigint) TO %I',scoped);
    EXECUTE format('COMMENT ON VIEW public.skadia_activity_lift_refs IS %L',snapshot::text);
END
$install$;
