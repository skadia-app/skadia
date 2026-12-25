-- Bind push device registrations to the signed-in account. The request role
-- lists and removes the registrations of its account. Registering goes
-- through one function whose owner can reach nothing but this table. Rules
-- and grants of other roles stay as they are; a starting state that cannot
-- be kept intact is refused.
DO $install$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    push_owner CONSTANT name := public.skadia_db_role('skadia_push');
    role_mark CONSTANT text := 'Skadia database role for ' || pg_catalog.current_database();
    marker CONSTANT text := 'Skadia push device request rules v1: ';
    request_policies CONSTANT name[] := ARRAY['request_push_device_account', 'request_push_device_delete',
        'request_push_device_read'];
    account_bound CONSTANT text :=
        $condition$user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid$condition$;
    read_columns CONSTANT name[] := ARRAY['id', 'user_id', 'token', 'platform', 'device_name', 'created_at',
        'last_used_at'];
    insert_columns CONSTANT name[] := ARRAY['user_id', 'token', 'platform', 'device_name', 'last_used_at'];
    update_columns CONSTANT name[] := ARRAY['id', 'user_id', 'platform', 'device_name', 'created_at',
        'last_used_at'];
    target CONSTANT regclass := 'public.device_tokens'::regclass;
    registration_name CONSTANT text := 'public.skadia_register_push_device(text, text, text)';
    migration_is_superuser CONSTANT boolean :=
        (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user);
    request_oid oid;
    push_oid oid;
    registration regprocedure;
    baseline pg_catalog.pg_class%ROWTYPE;
    col name;
    grantee name;
    policy_shape jsonb;
    registration_shape jsonb;
    all_acl jsonb;
    found text;
BEGIN
    LOCK TABLE ONLY public.device_tokens IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: incompatible request role %', request_role
            USING HINT = pg_catalog.format(
                'The role %I must exist without LOGIN, SUPERUSER and BYPASSRLS before upgrading; nothing was changed.',
                request_role);
    END IF;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
    IF pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: request role has owner rights on %', target
            USING HINT = pg_catalog.format(
                'Remove the role %I from %I, the owner of this table, before upgrading; nothing was changed.',
                request_role, pg_catalog.pg_get_userbyid(baseline.relowner));
    END IF;
    IF (SELECT count(*) FROM pg_catalog.pg_attribute
        WHERE attrelid = target AND attnum > 0 AND NOT attisdropped AND attname = ANY(read_columns))
       <> pg_catalog.cardinality(read_columns) THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: columns changed on %', target
            USING HINT = 'Restore the columns of this table before upgrading; nothing was changed.';
    END IF;
    IF EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name = baseline.relname) THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: conflicting rollback state for %', target
            USING HINT = 'Review the entry for this table in skadia_previous_request_rls before upgrading; nothing was changed.';
    END IF;
    IF EXISTS (SELECT FROM pg_catalog.pg_proc
               WHERE pronamespace = 'public'::regnamespace AND proname = 'skadia_register_push_device') THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: function name skadia_register_push_device is taken'
            USING HINT = 'Rename or remove that function before upgrading; nothing was changed.';
    END IF;
    -- Never adopt a same-named role: it may belong to another installation.
    IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = push_owner) THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: role % already exists', push_owner
            USING HINT = pg_catalog.format(
                'Review the role %I and remove it if nothing uses it before upgrading; nothing was changed.',
                push_owner);
    END IF;
    IF baseline.relrowsecurity OR baseline.relforcerowsecurity THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: unexpected row security state on %', target
            USING HINT = 'Review the row security of this table before upgrading; nothing was changed.';
    END IF;
    -- Enabling row security must not activate a dormant policy or take rows
    -- away from another role that reaches the table directly.
    SELECT pg_catalog.string_agg(pg_catalog.format('%I for %s', p.polname, (
               SELECT pg_catalog.string_agg(
                   CASE WHEN r = 0 THEN 'PUBLIC' ELSE pg_catalog.quote_ident(pg_catalog.pg_get_userbyid(r)) END,
                   ', ' ORDER BY r)
               FROM pg_catalog.unnest(p.polroles) AS r)), '; ' ORDER BY p.polname)
    INTO found FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target;
    IF found IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: existing policy on %: %', target, found
            USING HINT = pg_catalog.format(
                'Row security is off on this table, so these policies have no effect yet: %s. Drop them before upgrading; nothing was changed.',
                found);
    END IF;
    SELECT pg_catalog.string_agg(reaching.label, ', ' ORDER BY reaching.label) INTO found
    FROM (
        SELECT DISTINCT CASE WHEN held.grantee = 0 THEN 'PUBLIC'
                             ELSE pg_catalog.quote_ident(pg_catalog.pg_get_userbyid(held.grantee)) END AS label
        FROM (
            SELECT a.grantee, a.privilege_type FROM pg_catalog.aclexplode(baseline.relacl) AS a
            UNION ALL
            SELECT a.grantee, a.privilege_type
            FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
        ) AS held
        WHERE held.grantee <> baseline.relowner
          AND held.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
          -- A role that bypasses row security keeps its rows either way.
          AND NOT EXISTS (
              SELECT FROM pg_catalog.pg_roles AS r
              WHERE r.oid = held.grantee AND (r.rolsuper OR r.rolbypassrls)
          )
    ) AS reaching;
    IF found IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: existing grants for % on %', found, target
            USING HINT = pg_catalog.format(
                'With row security on, these would no longer reach the rows of this table: %s. Revoke their SELECT, INSERT, UPDATE and DELETE grants on the table and its columns before upgrading; nothing was changed.',
                found);
    END IF;

    INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
    VALUES (baseline.relname, false);

    EXECUTE pg_catalog.format(
        'CREATE ROLE %I NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS',
        push_owner);
    EXECUTE pg_catalog.format('COMMENT ON ROLE %I IS %L', push_owner, role_mark);
    SELECT oid INTO STRICT push_oid FROM pg_catalog.pg_roles WHERE rolname = push_owner;
    EXECUTE pg_catalog.format('GRANT USAGE ON SCHEMA public TO %I', push_owner);
    -- The registration statement compares the stored row with the new one,
    -- so its owner reads every column it may write.
    FOREACH col IN ARRAY read_columns LOOP
        EXECUTE pg_catalog.format('GRANT SELECT (%I) ON public.device_tokens TO %I', col, push_owner);
        EXECUTE pg_catalog.format('GRANT SELECT (%I) ON public.device_tokens TO %I', col, request_role);
    END LOOP;
    FOREACH col IN ARRAY insert_columns LOOP
        EXECUTE pg_catalog.format('GRANT INSERT (%I) ON public.device_tokens TO %I', col, push_owner);
    END LOOP;
    FOREACH col IN ARRAY update_columns LOOP
        EXECUTE pg_catalog.format('GRANT UPDATE (%I) ON public.device_tokens TO %I', col, push_owner);
    END LOOP;
    EXECUTE pg_catalog.format('GRANT DELETE ON public.device_tokens TO %I', request_role);

    EXECUTE pg_catalog.format(
        'CREATE POLICY request_push_device_account ON public.device_tokens AS RESTRICTIVE FOR ALL TO %I
             USING (%s) WITH CHECK (%s)', request_role, account_bound, account_bound);
    EXECUTE pg_catalog.format(
        'CREATE POLICY request_push_device_read ON public.device_tokens FOR SELECT TO %I USING (true)',
        request_role);
    EXECUTE pg_catalog.format(
        'CREATE POLICY request_push_device_delete ON public.device_tokens FOR DELETE TO %I USING (true)',
        request_role);
    EXECUTE pg_catalog.format(
        'CREATE POLICY push_device_registration ON public.device_tokens FOR ALL TO %I
             USING (true) WITH CHECK (true)', push_owner);
    -- FORCE stays off: the owner keeps deleting accounts, backing up and restoring.
    ALTER TABLE public.device_tokens ENABLE ROW LEVEL SECURITY;

    -- One statement covers every case, so requests for the same token follow
    -- each other. The function takes the account only from the request
    -- binding and returns nothing about the token.
    EXECUTE pg_catalog.format($create$
        CREATE FUNCTION public.skadia_register_push_device(p_token text, p_platform text, p_device_name text)
        RETURNS void
        LANGUAGE plpgsql
        SECURITY DEFINER
        SET search_path = pg_catalog, pg_temp
        AS $function$
        DECLARE
            account CONSTANT uuid := NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid;
        BEGIN
            -- A database restored without this role leaves the function with
            -- another owner. Stop instead of running with that owner's rights.
            IF current_user <> %L THEN
                RAISE EXCEPTION 'push device registration must run as its own database role'
                    USING ERRCODE = '42501',
                          HINT = 'Restore the owner of public.skadia_register_push_device and its grants from the source installation.';
            END IF;
            IF account IS NULL THEN
                RAISE EXCEPTION 'push device registration requires a request account'
                    USING ERRCODE = '42501';
            END IF;
            INSERT INTO public.device_tokens AS held (user_id, token, platform, device_name, last_used_at)
            VALUES (account, p_token, p_platform, p_device_name, pg_catalog.now())
            ON CONFLICT (token) DO UPDATE SET
                id = CASE WHEN held.user_id = EXCLUDED.user_id THEN held.id ELSE EXCLUDED.id END,
                created_at = CASE WHEN held.user_id = EXCLUDED.user_id
                                  THEN held.created_at ELSE EXCLUDED.created_at END,
                platform = CASE WHEN held.user_id = EXCLUDED.user_id THEN held.platform ELSE EXCLUDED.platform END,
                user_id = EXCLUDED.user_id,
                device_name = EXCLUDED.device_name,
                last_used_at = EXCLUDED.last_used_at;
        END
        $function$
    $create$, push_owner);
    registration := registration_name::regprocedure;

    -- Remove grants copied from installation defaults without changing the
    -- defaults or any existing object.
    EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', registration_name);
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_proc AS p
        CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
        JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE p.oid = registration AND a.grantee <> p.proowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION %s FROM %I CASCADE', registration_name, grantee);
    END LOOP;
    -- Grant before the transfer: afterwards a migration role without
    -- superuser rights could no longer grant on this function.
    EXECUTE pg_catalog.format('GRANT EXECUTE ON FUNCTION %s TO %I', registration_name, request_role);

    -- A non-superuser role creator has ADMIN but not SET by default. Enable
    -- only the migration transaction to transfer this one function.
    IF NOT migration_is_superuser THEN
        EXECUTE pg_catalog.format('GRANT CREATE ON SCHEMA public TO %I', push_owner);
        EXECUTE pg_catalog.format(
            'GRANT %I TO CURRENT_USER WITH INHERIT FALSE, SET TRUE GRANTED BY CURRENT_USER', push_owner);
    END IF;
    EXECUTE pg_catalog.format('ALTER FUNCTION %s OWNER TO %I', registration_name, push_owner);
    IF NOT migration_is_superuser THEN
        EXECUTE pg_catalog.format('REVOKE %I FROM CURRENT_USER GRANTED BY CURRENT_USER', push_owner);
        EXECUTE pg_catalog.format('REVOKE CREATE ON SCHEMA public FROM %I', push_owner);
    END IF;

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
    -- The request role must be able to register, and nobody else may.
    IF NOT pg_catalog.has_function_privilege(request_oid, registration, 'EXECUTE')
       OR registration_shape->>'owner' IS DISTINCT FROM push_owner::text
       OR registration_shape->'acl' IS DISTINCT FROM pg_catalog.jsonb_build_array(
              pg_catalog.jsonb_build_array(push_owner, push_owner, 'EXECUTE', false),
              pg_catalog.jsonb_build_array(push_owner, request_role, 'EXECUTE', false)) THEN
        RAISE EXCEPTION 'Cannot bind push device registrations: unexpected rights on the registration function'
            USING HINT = 'The migration role must be able to create roles and to grant on its own functions; nothing was changed.';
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
    -- Names, not catalog OIDs, keep this receipt valid after dump/restore.
    EXECUTE pg_catalog.format('COMMENT ON POLICY request_push_device_account ON public.device_tokens IS %L',
        marker || pg_catalog.jsonb_build_object(
            'version', 1, 'role', request_role, 'owner', pg_catalog.pg_get_userbyid(baseline.relowner),
            'policies', policy_shape, 'registration', registration_shape, 'installed_acl', all_acl
        )::text);
END
$install$;
