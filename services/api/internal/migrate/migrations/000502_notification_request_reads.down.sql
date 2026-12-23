DO $rollback$
DECLARE
    target CONSTANT regclass := 'public.notifications'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    managed_names CONSTANT name[] := ARRAY['request_notification_account', 'request_notification_read'];
    read_columns CONSTANT name[] := ARRAY['id', 'user_id', 'category', 'title', 'body', 'data', 'read', 'created_at'];
    marker CONSTANT text := 'Skadia notification request reads v1: ';
    request_oid oid;
    baseline pg_catalog.pg_class%ROWTYPE;
    was_enabled boolean;
    saved_comment text;
    receipt jsonb;
    added_columns name[];
    col name;
    all_acl jsonb;
    owned_acl jsonb;
    policy_shape jsonb;
BEGIN
    LOCK TABLE ONLY public.notifications IN ACCESS EXCLUSIVE MODE;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL OR pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: incompatible request role';
    END IF;
    SELECT s.was_enabled INTO was_enabled FROM public.skadia_previous_request_rls AS s
    WHERE relation_name = 'notifications' FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: missing rollback state';
    END IF;
    SELECT pg_catalog.obj_description(p.oid, 'pg_policy') INTO saved_comment
    FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = 'request_notification_account';
    IF pg_catalog.left(saved_comment, pg_catalog.length(marker)) IS DISTINCT FROM marker THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: missing policy receipt';
    END IF;
    BEGIN
        receipt := pg_catalog.substr(saved_comment, pg_catalog.length(marker) + 1)::jsonb;
    EXCEPTION WHEN invalid_text_representation THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: malformed policy receipt';
    END;
    IF receipt->>'version' IS DISTINCT FROM '1' OR
       receipt->>'role' IS DISTINCT FROM request_role::text OR
       receipt->>'owner' IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner) OR
       receipt->'was_enabled' IS DISTINCT FROM pg_catalog.to_jsonb(was_enabled) OR
       receipt->'was_forced' IS DISTINCT FROM pg_catalog.to_jsonb(baseline.relforcerowsecurity) OR
       NOT baseline.relrowsecurity OR
       pg_catalog.jsonb_typeof(receipt->'added_columns') IS DISTINCT FROM 'array' OR
       pg_catalog.jsonb_typeof(receipt->'owned_acl') IS DISTINCT FROM 'array' OR
       pg_catalog.jsonb_typeof(receipt->'installed_acl') IS DISTINCT FROM 'object' OR
       pg_catalog.jsonb_typeof(receipt->'policies') IS DISTINCT FROM 'array' THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: owner, row security or receipt changed';
    END IF;
    SELECT COALESCE(pg_catalog.array_agg(value::name), ARRAY[]::name[]) INTO added_columns
    FROM pg_catalog.jsonb_array_elements_text(receipt->'added_columns');
    IF NOT added_columns <@ read_columns OR
       pg_catalog.cardinality(added_columns) <> (SELECT count(DISTINCT value) FROM unnest(added_columns) AS value) OR
       (NOT was_enabled AND pg_catalog.cardinality(added_columns) <> 8) THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: invalid owned column list';
    END IF;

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
    IF policy_shape IS DISTINCT FROM receipt->'policies' OR
       pg_catalog.jsonb_array_length(policy_shape) <> (CASE WHEN was_enabled THEN 1 ELSE 2 END) OR
       EXISTS (
           SELECT FROM pg_catalog.pg_policy AS p
           WHERE p.polrelid = target AND p.polname = 'request_notification_read'
             AND pg_catalog.obj_description(p.oid, 'pg_policy') IS NOT NULL
       ) THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: managed policies changed';
    END IF;
    SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
            att.attname, pg_catalog.pg_get_userbyid(a.grantor), a.is_grantable
        ) ORDER BY att.attname, pg_catalog.pg_get_userbyid(a.grantor)), '[]'::jsonb) INTO owned_acl
        FROM pg_catalog.pg_attribute AS att
        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
        WHERE att.attrelid = target AND att.attname = ANY(added_columns)
          AND att.attnum > 0 AND NOT att.attisdropped
          AND a.grantee = request_oid AND a.privilege_type = 'SELECT';
    IF owned_acl IS DISTINCT FROM receipt->'owned_acl' THEN
        RAISE EXCEPTION 'Cannot roll back notification reads: owned column grants changed';
    END IF;
    IF NOT was_enabled THEN
        -- Disabling RLS with a later policy or grant could expose rows. Refuse
        -- before any mutation instead of deleting the independent change.
        IF EXISTS (
            SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND NOT (polname = ANY(managed_names))
        ) THEN
            RAISE EXCEPTION 'Cannot roll back notification reads: independent policies added';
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
        IF all_acl IS DISTINCT FROM receipt->'installed_acl' THEN
            RAISE EXCEPTION 'Cannot roll back notification reads: independent grants changed';
        END IF;
    END IF;

    FOREACH col IN ARRAY added_columns
    LOOP
        -- No CASCADE: an unexpected dependency must abort the rollback, not
        -- remove operator-owned access. Pre-existing grants are untouched.
        EXECUTE pg_catalog.format('REVOKE SELECT (%I) ON public.notifications FROM %I', col, request_role);
    END LOOP;
    DROP POLICY request_notification_account ON public.notifications;
    IF NOT was_enabled THEN
        DROP POLICY request_notification_read ON public.notifications;
        ALTER TABLE public.notifications DISABLE ROW LEVEL SECURITY;
    END IF;
    DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'notifications';
END
$rollback$;
