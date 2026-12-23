-- Preserve existing policies and grants. Only an unprotected stock table
-- receives the permissive SELECT policy; an existing default-deny stays deny.
DO $install$
DECLARE
    target CONSTANT regclass := 'public.notifications'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    managed_names CONSTANT name[] := ARRAY['request_notification_account', 'request_notification_read'];
    read_columns CONSTANT name[] := ARRAY['id', 'user_id', 'category', 'title', 'body', 'data', 'read', 'created_at'];
    request_oid oid;
    baseline pg_catalog.pg_class%ROWTYPE;
    added_columns name[] := ARRAY[]::name[];
    col name;
    all_acl jsonb;
    owned_acl jsonb;
    policy_shape jsonb;
    receipt jsonb;
BEGIN
    LOCK TABLE ONLY public.notifications IN ACCESS EXCLUSIVE MODE;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL OR pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
        RAISE EXCEPTION 'Cannot scope notification reads: incompatible request role';
    END IF;
    -- A forced, non-bypass owner can inherit this SELECT restriction through
    -- Request. Its existing read policy may also be needed by UPDATE/DELETE
    -- WHERE clauses. Refuse that producer setup, not FORCE or pure INSERT.
    IF baseline.relrowsecurity AND baseline.relforcerowsecurity AND
       EXISTS (SELECT FROM pg_catalog.pg_roles
               WHERE oid = baseline.relowner AND NOT (rolsuper OR rolbypassrls)) AND
       pg_catalog.pg_has_role(baseline.relowner, request_oid, 'USAGE') AND
       EXISTS (
           SELECT FROM pg_catalog.pg_policy AS p
           WHERE p.polrelid = target AND p.polpermissive AND p.polcmd IN ('r', '*')
             AND EXISTS (
                 SELECT FROM unnest(p.polroles) AS applies(role_oid)
                 WHERE CASE WHEN applies.role_oid = 0 THEN true
                            ELSE pg_catalog.pg_has_role(baseline.relowner, applies.role_oid, 'USAGE') END
             )
       ) THEN
        RAISE EXCEPTION 'Cannot scope notification reads: forced owner inherits the request role and has a read policy'
            USING HINT = 'Producer reads and WHERE-based writes could be filtered; separate the owner path from Request before upgrading. Existing configuration was not changed.';
    END IF;
    -- Existing non-owner producers can also inherit Request's SELECT policies.
    -- Refuse only roles affected by that membership and an existing read policy;
    -- independent producers, non-inherited membership and pure INSERT stay valid.
    IF baseline.relrowsecurity AND EXISTS (
        SELECT FROM pg_catalog.pg_roles AS r
        WHERE r.oid NOT IN (request_oid, baseline.relowner)
          AND NOT (r.rolsuper OR r.rolbypassrls)
          AND pg_catalog.pg_has_role(r.oid, request_oid, 'USAGE')
          AND EXISTS (
              SELECT FROM pg_catalog.pg_policy AS p
              WHERE p.polrelid = target AND p.polpermissive AND p.polcmd IN ('r', '*')
                AND EXISTS (
                    SELECT FROM unnest(p.polroles) AS applies(role_oid)
                    WHERE CASE WHEN applies.role_oid = 0 THEN true
                               ELSE pg_catalog.pg_has_role(r.oid, applies.role_oid, 'USAGE') END
                )
          )
    ) THEN
        RAISE EXCEPTION 'Cannot scope notification reads: non-owner inherits the request role and has a read policy'
            USING HINT = 'Producer reads and WHERE-based writes could be filtered; separate the producer path from Request before upgrading. Existing configuration was not changed.';
    END IF;
    IF EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name = 'notifications') OR
       EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = ANY(managed_names)) THEN
        RAISE EXCEPTION 'Cannot scope notification reads: conflicting rollback state or policy name';
    END IF;
    IF (SELECT count(*) FROM pg_catalog.pg_attribute
        WHERE attrelid = target AND attnum > 0 AND NOT attisdropped AND attname = ANY(read_columns)) <> 8 THEN
        RAISE EXCEPTION 'Cannot scope notification reads: notification columns changed';
    END IF;
    -- Enabling RLS must not activate dormant policies or change another
    -- non-owner's explicit row access. Do not inspect unrelated cluster roles.
    IF NOT baseline.relrowsecurity AND (
        baseline.relforcerowsecurity OR
        EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target) OR
        EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a
            WHERE a.grantee <> baseline.relowner
              AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
        ) OR EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
              AND a.grantee <> baseline.relowner
              AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE')
        )
    ) THEN
        RAISE EXCEPTION 'Cannot scope notification reads: inactive custom row security or non-owner row access'
            USING HINT = 'Review notifications policies and grants before upgrading; nothing was changed.';
    END IF;

    INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
    VALUES ('notifications', baseline.relrowsecurity);
    EXECUTE pg_catalog.format(
        'CREATE POLICY request_notification_account ON public.notifications
         AS RESTRICTIVE FOR SELECT TO %I USING (
             user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid
         )', request_role);
    IF NOT baseline.relrowsecurity THEN
        EXECUTE pg_catalog.format(
            'CREATE POLICY request_notification_read ON public.notifications
             FOR SELECT TO %I USING (true)', request_role);
    END IF;

    FOREACH col IN ARRAY read_columns
    LOOP
        -- A pre-existing direct grant, including WITH GRANT OPTION or another
        -- grantor, belongs to the operator and must not be re-granted/revoked.
        IF NOT EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid = target AND att.attname = col
              AND a.grantee = request_oid AND a.privilege_type = 'SELECT'
        ) THEN
            EXECUTE pg_catalog.format('GRANT SELECT (%I) ON public.notifications TO %I', col, request_role);
            added_columns := pg_catalog.array_append(added_columns, col);
        END IF;
    END LOOP;
    ALTER TABLE public.notifications ENABLE ROW LEVEL SECURITY;
    -- FORCE is deliberately unchanged, as are all producer/write policies.
    SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
            att.attname, pg_catalog.pg_get_userbyid(a.grantor), a.is_grantable
        ) ORDER BY att.attname, pg_catalog.pg_get_userbyid(a.grantor)), '[]'::jsonb) INTO owned_acl
        FROM pg_catalog.pg_attribute AS att
        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
        WHERE att.attrelid = target AND att.attname = ANY(added_columns)
          AND att.attnum > 0 AND NOT att.attisdropped
          AND a.grantee = request_oid AND a.privilege_type = 'SELECT';
    IF pg_catalog.jsonb_array_length(owned_acl) <> pg_catalog.cardinality(added_columns) OR EXISTS (
        SELECT FROM pg_catalog.jsonb_array_elements(owned_acl) AS item
        WHERE item->>1 IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner)
           OR item->>2 IS DISTINCT FROM 'false'
    ) THEN
        RAISE EXCEPTION 'Cannot scope notification reads: unexpected grant ownership';
    END IF;
    SELECT pg_catalog.jsonb_build_object(
            'table', COALESCE((
                SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                    pg_catalog.pg_get_userbyid(a.grantor),
                    CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                    a.privilege_type, a.is_grantable
                ) ORDER BY pg_catalog.pg_get_userbyid(a.grantor),
                    CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                    a.privilege_type)
                FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) AS a
            ), '[]'::jsonb),
            'columns', COALESCE((
                SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                    att.attname, pg_catalog.pg_get_userbyid(a.grantor),
                    CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                    a.privilege_type, a.is_grantable
                ) ORDER BY att.attname, pg_catalog.pg_get_userbyid(a.grantor),
                    CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                    a.privilege_type)
                FROM pg_catalog.pg_attribute AS att
                CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
            ), '[]'::jsonb)
        ) INTO all_acl
        FROM pg_catalog.pg_class AS c WHERE c.oid = target;
    -- Follow existing migrations: canonical deparse with no lasting GUC change.
    BEGIN
        SET LOCAL search_path TO pg_catalog;
        SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                p.polname, p.polcmd::text, p.polpermissive,
                p.polroles = ARRAY[request_oid],
                pg_catalog.pg_get_expr(p.polqual, p.polrelid),
                pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)
            ) ORDER BY p.polname) INTO policy_shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
        RAISE SQLSTATE 'SKN17' USING MESSAGE = 'Restore notification policy deparse search path';
    EXCEPTION WHEN SQLSTATE 'SKN17' THEN
        NULL;
    END;
    receipt := pg_catalog.jsonb_build_object(
        'version', 1, 'role', request_role, 'owner', pg_catalog.pg_get_userbyid(baseline.relowner),
        'was_enabled', baseline.relrowsecurity, 'was_forced', baseline.relforcerowsecurity,
        'added_columns', added_columns, 'owned_acl', owned_acl, 'installed_acl', all_acl,
        'policies', policy_shape
    );
    -- Names, not catalog OIDs, keep this receipt valid after dump/restore.
    EXECUTE pg_catalog.format('COMMENT ON POLICY request_notification_account ON public.notifications IS %L',
        'Skadia notification request reads v1: ' || receipt::text);
END
$install$;
