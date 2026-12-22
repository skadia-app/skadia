DO $install$
DECLARE
    scoped CONSTANT name := public.skadia_db_role('skadia_request');
    scoped_oid CONSTANT oid := scoped::regrole::oid;
    target regclass;
    baseline pg_catalog.pg_class%ROWTYPE;
    owns_row text;
    granted text[];
    operation record;
    installed_shape text;
    managed_names CONSTANT name[] := ARRAY['request_best_effort_account', 'request_best_effort_read',
                                           'request_best_effort_insert', 'request_best_effort_delete'];
BEGIN
    LOCK TABLE ONLY public.best_efforts, ONLY public.best_effort_exclusions IN ACCESS EXCLUSIVE MODE;
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE oid = scoped_oid AND NOT (rolsuper OR rolbypassrls)) THEN
        RAISE EXCEPTION 'Cannot scope best effort access: incompatible request role';
    END IF;

    FOREACH target IN ARRAY ARRAY['public.best_efforts'::regclass, 'public.best_effort_exclusions'::regclass]
    LOOP
        SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
        granted := CASE WHEN target = 'public.best_efforts'::regclass THEN ARRAY['SELECT']
                        ELSE ARRAY['SELECT', 'INSERT', 'DELETE'] END;
        IF pg_catalog.pg_has_role(scoped_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot scope best effort access: request role has owner rights on %', target;
        END IF;
        IF EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS grant_entry
            WHERE grant_entry.grantee = scoped_oid AND grant_entry.privilege_type = ANY(granted)
        ) THEN
            RAISE EXCEPTION 'Cannot scope best effort access: overlapping direct request grant on %', target;
        END IF;
        -- Enabling RLS must not turn dormant policies on or take away existing
        -- direct row access when an operator has not enabled it on this table.
        IF NOT baseline.relrowsecurity AND (
            EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target) OR
            EXISTS (
                SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS grant_entry
                WHERE grant_entry.grantee <> baseline.relowner
                  AND grant_entry.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
            ) OR EXISTS (
                SELECT FROM pg_catalog.pg_attribute AS att
                CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS grant_entry
                WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
                  AND grant_entry.grantee <> baseline.relowner
                  AND grant_entry.privilege_type IN ('SELECT', 'INSERT', 'UPDATE')
            )
        ) THEN
            RAISE EXCEPTION 'Cannot scope best effort access: existing inactive row security configuration on %', target;
        END IF;
        IF EXISTS (
            SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = ANY(managed_names)
        ) THEN
            RAISE EXCEPTION 'Cannot scope best effort access: conflicting policy name on %', target;
        END IF;

        INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
        VALUES (baseline.relname, baseline.relrowsecurity);
        owns_row := format($condition$
            user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
            AND EXISTS (
                SELECT FROM public.activities AS parent
                WHERE parent.id = %1$s.activity_id AND parent.user_id = %1$s.user_id
            )$condition$, target);
        EXECUTE format('CREATE POLICY request_best_effort_account ON %s AS RESTRICTIVE FOR ALL TO %I
                        USING (%s) WITH CHECK (%s)', target, scoped, owns_row, owns_row);

        -- Preserve the effective policy chosen by the operator when it already
        -- applies to this role and command. Supply the permissive half of the
        -- policy only for commands not covered by an existing policy.
        FOR operation IN
            SELECT * FROM (VALUES
                ('r', 'SELECT', 'request_best_effort_read', 'USING (true)'),
                ('a', 'INSERT', 'request_best_effort_insert', 'WITH CHECK (true)'),
                ('d', 'DELETE', 'request_best_effort_delete', 'USING (true)')
            ) AS allowed(code, verb, policy_name, clause)
            WHERE allowed.verb = ANY(granted)
        LOOP
            IF NOT EXISTS (
                SELECT FROM pg_catalog.pg_policy AS existing
                WHERE existing.polrelid = target AND existing.polname <> 'request_best_effort_account'
                  AND existing.polcmd::text IN ('*', operation.code)
                  AND EXISTS (
                      SELECT FROM unnest(existing.polroles) AS applies(role_oid)
                      WHERE CASE WHEN applies.role_oid = 0 THEN true
                                 ELSE pg_catalog.pg_has_role(scoped_oid, applies.role_oid, 'USAGE') END
                  )
            ) THEN
                EXECUTE format('CREATE POLICY %I ON %s FOR %s TO %I %s',
                               operation.policy_name, target, operation.verb, scoped, operation.clause);
            END IF;
        END LOOP;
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
        EXECUTE format('COMMENT ON POLICY request_best_effort_account ON %s IS %L', target,
                       'Skadia scoped best effort policies: ' || installed_shape);
        EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
        EXECUTE format('GRANT %s ON TABLE %s TO %I', array_to_string(granted, ', '), target, scoped);
    END LOOP;
END
$install$;
