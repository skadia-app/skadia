-- Remove only what the upgrade installed. A rule, grant, function or owner
-- that changed since then stops the rollback, and so does any later rule or
-- grant of another role: turning row security off could expose rows to it.
DO $rollback$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    push_owner CONSTANT name := public.skadia_db_role('skadia_push');
    role_mark CONSTANT text := 'Skadia database role for ' || pg_catalog.current_database();
    marker CONSTANT text := 'Skadia push device request rules v1: ';
    request_policies CONSTANT name[] := ARRAY['request_push_device_account', 'request_push_device_delete',
        'request_push_device_read'];
    read_columns CONSTANT name[] := ARRAY['id', 'user_id', 'token', 'platform', 'device_name', 'created_at',
        'last_used_at'];
    insert_columns CONSTANT name[] := ARRAY['user_id', 'token', 'platform', 'device_name', 'last_used_at'];
    update_columns CONSTANT name[] := ARRAY['id', 'user_id', 'platform', 'device_name', 'created_at',
        'last_used_at'];
    target CONSTANT regclass := 'public.device_tokens'::regclass;
    registration_name CONSTANT text := 'public.skadia_register_push_device(text, text, text)';
    request_oid oid;
    push_oid oid;
    registration regprocedure;
    baseline pg_catalog.pg_class%ROWTYPE;
    col name;
    policy_shape jsonb;
    registration_shape jsonb;
    all_acl jsonb;
    receipt jsonb;
    saved_comment text;
    policy_labels jsonb;
    found text;
    also text;
BEGIN
    LOCK TABLE ONLY public.device_tokens IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: incompatible request role %', request_role
            USING HINT = pg_catalog.format(
                'The role %I must exist without LOGIN, SUPERUSER and BYPASSRLS before rolling back; nothing was changed.',
                request_role);
    END IF;
    -- Only remove the role this database's upgrade created.
    SELECT oid INTO push_oid FROM pg_catalog.pg_roles
    WHERE rolname = push_owner AND pg_catalog.shobj_description(oid, 'pg_authid') = role_mark;
    registration := pg_catalog.to_regprocedure(registration_name);
    IF push_oid IS NULL OR registration IS NULL THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: registration function or its role is missing'
            USING HINT = pg_catalog.format(
                'The function %s and the role %I with the comment %L must exist. Restore them from the source installation before rolling back; nothing was changed.',
                registration_name, push_owner, role_mark);
    END IF;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
    IF NOT baseline.relrowsecurity OR baseline.relforcerowsecurity THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: row security changed on %', target
            USING HINT = 'Row security of this table must be enabled and not forced before rolling back; nothing was changed.';
    END IF;
    IF NOT EXISTS (
        SELECT FROM public.skadia_previous_request_rls
        WHERE relation_name = baseline.relname AND NOT was_enabled
    ) THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: missing rollback state for %', target
            USING HINT = 'The entry for this table in skadia_previous_request_rls must exist with was_enabled = false. Restore it before rolling back; nothing was changed.';
    END IF;
    SELECT pg_catalog.obj_description(p.oid, 'pg_policy') INTO saved_comment
    FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = 'request_push_device_account';
    IF pg_catalog.left(saved_comment, pg_catalog.length(marker)) IS DISTINCT FROM marker THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: missing policy receipt on %', target
            USING HINT = 'Restore the policy request_push_device_account and the comment the upgrade wrote on it before rolling back; nothing was changed.';
    END IF;
    BEGIN
        receipt := pg_catalog.substr(saved_comment, pg_catalog.length(marker) + 1)::jsonb;
    EXCEPTION WHEN invalid_text_representation THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: malformed policy receipt on %', target
            USING HINT = 'Restore the comment the upgrade wrote on the policy request_push_device_account before rolling back; nothing was changed.';
    END;
    IF receipt->>'version' IS DISTINCT FROM '1' OR
       receipt->>'role' IS DISTINCT FROM request_role::text OR
       receipt->>'owner' IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner) THEN
        RAISE EXCEPTION 'Cannot roll back push device registrations: owner, role or receipt changed on %', target
            USING HINT = pg_catalog.format(
                'The upgrade recorded the table owner %s and the request role %s; now they are %I and %I. Restore the recorded state before rolling back; nothing was changed.',
                COALESCE(pg_catalog.quote_ident(receipt->>'owner'), 'unknown'),
                COALESCE(pg_catalog.quote_ident(receipt->>'role'), 'unknown'),
                pg_catalog.pg_get_userbyid(baseline.relowner), request_role);
    END IF;
    -- Name each policy with its roles in the hints below.
    SELECT COALESCE(pg_catalog.jsonb_object_agg(p.polname::text, pg_catalog.format('%I for %s', p.polname, (
               SELECT pg_catalog.string_agg(
                   CASE WHEN r = 0 THEN 'PUBLIC' ELSE pg_catalog.quote_ident(pg_catalog.pg_get_userbyid(r)) END,
                   ', ' ORDER BY r)
               FROM pg_catalog.unnest(p.polroles) AS r))), '{}'::jsonb)
    INTO policy_labels FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target;

    -- Deparse with a fixed search path, so the receipt does not depend on
    -- the session; the block leaves no lasting setting behind.
    BEGIN
        SET LOCAL search_path TO pg_catalog;
        SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                p.polname, p.polcmd::text, p.polpermissive, p.polroles = ARRAY[request_oid],
                pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)
            ) ORDER BY p.polname) INTO policy_shape
        FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(request_policies);
        SELECT pg_catalog.jsonb_build_object(
            'owner', pg_catalog.pg_get_userbyid(f.proowner), 'definer', f.prosecdef,
            'settings', pg_catalog.to_jsonb(f.proconfig), 'body', pg_catalog.md5(f.prosrc),
            'acl', (SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                        pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type, a.is_grantable
                    ) ORDER BY CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END)
                    FROM pg_catalog.aclexplode(COALESCE(f.proacl, pg_catalog.acldefault('f', f.proowner))) AS a),
            'policy', (SELECT pg_catalog.jsonb_build_array(
                        p.polcmd::text, p.polpermissive, p.polroles = ARRAY[push_oid],
                        pg_catalog.pg_get_expr(p.polqual, p.polrelid),
                        pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid))
                    FROM pg_catalog.pg_policy AS p
                    WHERE p.polrelid = target AND p.polname = 'push_device_registration')
        ) INTO registration_shape
        FROM pg_catalog.pg_proc AS f WHERE f.oid = registration;
        RAISE SQLSTATE 'SKP38' USING MESSAGE = 'Restore push device policy deparse search path';
    EXCEPTION WHEN SQLSTATE 'SKP38' THEN
        NULL;
    END;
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
    IF policy_shape IS DISTINCT FROM receipt->'policies' OR EXISTS (
        SELECT FROM pg_catalog.pg_policy AS p
        WHERE p.polrelid = target AND p.polname <> 'request_push_device_account'
          AND pg_catalog.obj_description(p.oid, 'pg_policy') IS NOT NULL
    ) THEN
        SELECT pg_catalog.string_agg(
                   COALESCE(policy_labels->>managed::text, pg_catalog.format('%I (missing)', managed)),
                   '; ' ORDER BY managed)
        INTO found FROM pg_catalog.unnest(request_policies) AS managed;
        SELECT pg_catalog.string_agg(policy_labels->>p.polname::text, '; ' ORDER BY p.polname) INTO also
        FROM pg_catalog.pg_policy AS p
        WHERE p.polrelid = target AND p.polname <> 'request_push_device_account'
          AND pg_catalog.obj_description(p.oid, 'pg_policy') IS NOT NULL;
        RAISE EXCEPTION 'Cannot roll back push device registrations: managed policies changed on %', target
            USING HINT = pg_catalog.concat(
                pg_catalog.format('These policies must be as the upgrade left them, for the role %I only: %s. ',
                    request_role, found),
                'Remove the comment from these policies: ' || also || '. ',
                'Restore that state before rolling back; nothing was changed.');
    END IF;
    IF registration_shape IS DISTINCT FROM receipt->'registration' THEN
        SELECT pg_catalog.string_agg(DISTINCT held.entry->>1, ', ') INTO found
        FROM pg_catalog.jsonb_array_elements(CASE
            WHEN pg_catalog.jsonb_typeof(registration_shape->'acl') = 'array'
            THEN registration_shape->'acl' ELSE '[]'::jsonb END) AS held(entry);
        RAISE EXCEPTION 'Cannot roll back push device registrations: registration function, its owner or its policy changed'
            USING HINT = pg_catalog.format(
                'The function %s must have the body and settings the upgrade wrote, be owned by %I and be executable by %I only; the policy push_device_registration must be for %I only. Now the function is owned by %s and executable by %s, and the policy is %s. Restore that state before rolling back; nothing was changed.',
                registration_name, push_owner, request_role, push_owner,
                COALESCE(pg_catalog.quote_ident(registration_shape->>'owner'), 'nobody'),
                COALESCE(found, 'nobody'),
                COALESCE(policy_labels->>'push_device_registration', 'missing'));
    END IF;
    -- Disabling row security with a later policy or grant could expose
    -- rows. Refuse instead of deleting the independent change.
    IF EXISTS (
        SELECT FROM pg_catalog.pg_policy
        WHERE polrelid = target AND NOT (polname = ANY(request_policies || 'push_device_registration'::name))
    ) OR all_acl IS DISTINCT FROM receipt->'installed_acl' THEN
        SELECT pg_catalog.string_agg(later.value, '; ' ORDER BY later.key) INTO found
        FROM pg_catalog.jsonb_each_text(policy_labels) AS later
        WHERE NOT (later.key = ANY(request_policies::text[] || 'push_device_registration'::text));
        -- Grantees whose entries differ from the receipt, in either direction.
        WITH now_held AS (
            SELECT e AS entry, e->>1 AS grantee FROM pg_catalog.jsonb_array_elements(all_acl->'table') AS e
            UNION ALL
            SELECT e, e->>2 FROM pg_catalog.jsonb_array_elements(all_acl->'columns') AS e
        ), installed AS (
            SELECT e AS entry, e->>1 AS grantee
            FROM pg_catalog.jsonb_array_elements(CASE
                WHEN pg_catalog.jsonb_typeof(receipt->'installed_acl'->'table') = 'array'
                THEN receipt->'installed_acl'->'table' ELSE '[]'::jsonb END) AS e
            UNION ALL
            SELECT e, e->>2
            FROM pg_catalog.jsonb_array_elements(CASE
                WHEN pg_catalog.jsonb_typeof(receipt->'installed_acl'->'columns') = 'array'
                THEN receipt->'installed_acl'->'columns' ELSE '[]'::jsonb END) AS e
        )
        SELECT pg_catalog.string_agg(changed.grantee, ', ' ORDER BY changed.grantee) INTO also
        FROM (
            (SELECT grantee FROM now_held WHERE entry NOT IN (SELECT entry FROM installed))
            UNION
            (SELECT grantee FROM installed WHERE entry NOT IN (SELECT entry FROM now_held))
        ) AS changed;
        RAISE EXCEPTION 'Cannot roll back push device registrations: policies or grants changed on %', target
            USING HINT = pg_catalog.concat(
                'Turning row security off would open every row of this table to each role that holds a grant on it. ',
                'Drop the policies added since the upgrade: ' || found || '. ',
                'Restore the grants the upgrade left for: ' || also || '. ',
                'Then roll back; nothing was changed.');
    END IF;

    -- Permit a non-superuser migration role to drop the owned function without
    -- leaving a membership grant; dropping the role removes the grant below.
    IF NOT (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
        EXECUTE pg_catalog.format(
            'GRANT %I TO CURRENT_USER WITH INHERIT TRUE, SET FALSE GRANTED BY CURRENT_USER', push_owner);
    END IF;
    DROP FUNCTION public.skadia_register_push_device(text, text, text);
    DROP POLICY push_device_registration ON public.device_tokens;
    DROP POLICY request_push_device_account ON public.device_tokens;
    DROP POLICY request_push_device_delete ON public.device_tokens;
    DROP POLICY request_push_device_read ON public.device_tokens;
    -- No CASCADE: an unexpected dependency must abort the rollback.
    FOREACH col IN ARRAY read_columns LOOP
        EXECUTE pg_catalog.format('REVOKE SELECT (%I) ON public.device_tokens FROM %I', col, push_owner);
        EXECUTE pg_catalog.format('REVOKE SELECT (%I) ON public.device_tokens FROM %I', col, request_role);
    END LOOP;
    FOREACH col IN ARRAY insert_columns LOOP
        EXECUTE pg_catalog.format('REVOKE INSERT (%I) ON public.device_tokens FROM %I', col, push_owner);
    END LOOP;
    FOREACH col IN ARRAY update_columns LOOP
        EXECUTE pg_catalog.format('REVOKE UPDATE (%I) ON public.device_tokens FROM %I', col, push_owner);
    END LOOP;
    EXECUTE pg_catalog.format('REVOKE DELETE ON public.device_tokens FROM %I', request_role);
    EXECUTE pg_catalog.format('REVOKE USAGE ON SCHEMA public FROM %I', push_owner);
    ALTER TABLE public.device_tokens DISABLE ROW LEVEL SECURITY;
    DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'device_tokens';
    EXECUTE pg_catalog.format('DROP ROLE %I', push_owner);
END
$rollback$;
