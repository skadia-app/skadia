-- Readers under the request role need single fields of their own account, but
-- the role has no privilege on public.users. The view shows these fields of
-- the bound account's row and nothing else; its owner reads the table. The
-- guard runs with the rights of the caller and returns the key of that row,
-- so no row can be read unless the guard has accepted the very statement.
DO $install$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    request_oid oid;
    sources text;
    grantee name;
BEGIN
    LOCK TABLE ONLY public.users IN ACCESS SHARE MODE;

    -- Only what concerns the request role decides. Privileges of other roles
    -- on users and policies without row-level security do not count.
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL
       OR NOT pg_catalog.has_schema_privilege(request_oid, 'public', 'USAGE')
       OR NOT pg_catalog.has_function_privilege(request_oid, 'public.skadia_db_role(text, text)', 'EXECUTE') THEN
        RAISE EXCEPTION 'Cannot install account profile: the request role is missing or unusable'
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('Role %I must exist without LOGIN, SUPERUSER and BYPASSRLS, with USAGE on schema public and EXECUTE on public.skadia_db_role(text, text). Restore that, then start the upgrade again. Nothing was changed.', request_role);
    END IF;
    IF pg_catalog.has_any_column_privilege(request_oid, 'public.users', 'SELECT, INSERT, UPDATE, REFERENCES')
       OR pg_catalog.has_table_privilege(request_oid, 'public.users', 'DELETE, TRUNCATE, TRIGGER, MAINTAIN')
       OR (SELECT pg_catalog.pg_has_role(request_oid, relowner, 'USAGE')
           FROM pg_catalog.pg_class WHERE oid = 'public.users'::regclass) THEN
        -- The hint names where the privileges come from: PUBLIC, the role
        -- itself or a role it inherits from.
        SELECT pg_catalog.string_agg(DISTINCT COALESCE(pg_catalog.quote_ident(r.rolname), 'PUBLIC'), ', ')
        INTO sources
        FROM (SELECT relacl AS acl FROM pg_catalog.pg_class WHERE oid = 'public.users'::regclass
              UNION ALL
              SELECT attacl FROM pg_catalog.pg_attribute
              WHERE attrelid = 'public.users'::regclass AND attnum > 0 AND NOT attisdropped) AS granted
        CROSS JOIN LATERAL pg_catalog.aclexplode(granted.acl) AS a
        LEFT JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE a.grantee = 0 OR pg_catalog.pg_has_role(request_oid, a.grantee, 'USAGE');
        RAISE EXCEPTION 'Cannot install account profile: the request role has privileges on public.users'
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('Role %I must have no privilege on public.users. It has some through: %s. Revoke them there (a privilege of PUBLIC belongs to every role) or end the membership that passes them on, also one in the owner of the table. Then start the upgrade again. Nothing was changed.', request_role, COALESCE(sources, 'a role membership'));
    END IF;
    IF (SELECT relrowsecurity OR relforcerowsecurity
        FROM pg_catalog.pg_class WHERE oid = 'public.users'::regclass) THEN
        RAISE EXCEPTION 'Cannot install account profile: public.users has row-level security'
            USING ERRCODE = '0A000',
                  HINT = 'The account profile view reads public.users with the rights of its owner and would bypass these rules. Disable row-level security on public.users, also FORCE, then start the upgrade again. Nothing was changed.';
    END IF;
    IF pg_catalog.to_regclass('public.skadia_account_profile') IS NOT NULL
       OR pg_catalog.to_regprocedure('public.skadia_account_profile_guard()') IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot install account profile: a reserved name is in use'
            USING ERRCODE = '0A000',
                  HINT = 'Rename or drop public.skadia_account_profile and public.skadia_account_profile_guard(), then start the upgrade again. Nothing was changed.';
    END IF;

    CREATE FUNCTION public.skadia_account_profile_guard() RETURNS uuid
    LANGUAGE plpgsql VOLATILE SECURITY INVOKER
    SET search_path = pg_catalog
    AS $guard$
    DECLARE
        account CONSTANT uuid := NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid;
    BEGIN
        IF CURRENT_USER <> public.skadia_db_role('skadia_request')
           OR account IS NULL
           OR account = '00000000-0000-0000-0000-000000000000'::uuid
           OR NOT EXISTS (
               SELECT FROM pg_catalog.pg_roles
               WHERE rolname = CURRENT_USER AND NOT (rolcanlogin OR rolsuper OR rolbypassrls)
           ) THEN
            RAISE EXCEPTION 'Account profile requires a bound request account'
                USING ERRCODE = '42501';
        END IF;
        -- The view reads users as its owner and would bypass row-level
        -- security that was enabled after the installation. This check uses
        -- the current state of the table, also inside an older snapshot, and
        -- needs the rights of the caller. For a member of the table owner it
        -- reports nothing, so such a caller is refused as well.
        IF pg_catalog.row_security_active('public.users'::regclass)
           OR (SELECT pg_catalog.pg_has_role(CURRENT_USER, relowner, 'USAGE')
               FROM pg_catalog.pg_class WHERE oid = 'public.users'::regclass) THEN
            RAISE EXCEPTION 'Account profile is unavailable: public.users has row-level security or the request role inherits its owner'
                USING ERRCODE = '0A000',
                      HINT = 'Disable row-level security on public.users and remove the membership of the request role in the owner of the table.';
        END IF;
        RETURN account;
    END
    $guard$;

    -- The guard is new. Privileges that the default privileges of this
    -- installation gave to other roles are removed again.
    REVOKE ALL ON FUNCTION public.skadia_account_profile_guard() FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_proc AS p
        CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
        JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE p.oid = 'public.skadia_account_profile_guard()'::regprocedure AND a.grantee <> p.proowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION public.skadia_account_profile_guard() FROM %I CASCADE', grantee);
    END LOOP;
    EXECUTE pg_catalog.format('GRANT EXECUTE ON FUNCTION public.skadia_account_profile_guard() TO %I', request_role);

    -- A later migration adds a field with CREATE OR REPLACE VIEW: it appends
    -- the column and repeats both options, which replacing resets, while
    -- owner, privileges and guard stay. A view never loses a column, so the
    -- downgrade of that migration checks the extended view like the downgrade
    -- of this one, drops it, runs the statements from here to the end of this
    -- block again and gives the view the owner it had; the default privileges
    -- of the installation apply to the new view and are removed here.
    CREATE VIEW public.skadia_account_profile
    WITH (security_invoker = false, security_barrier = true) AS
    SELECT u.timezone, u.height_cm
    FROM public.users AS u
    WHERE u.id = (SELECT public.skadia_account_profile_guard());

    REVOKE ALL ON TABLE public.skadia_account_profile FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS a
        JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE c.oid = 'public.skadia_account_profile'::regclass AND a.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_account_profile FROM %I CASCADE', grantee);
    END LOOP;
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_account_profile TO %I', request_role);
END
$install$;
