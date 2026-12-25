DO $rollback$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    request_oid CONSTANT oid := (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = request_role);
    installed_view CONSTANT oid := pg_catalog.to_regclass('public.skadia_account_profile');
    installed_guard CONSTANT oid := pg_catalog.to_regprocedure('public.skadia_account_profile_guard()');
    changed text;
    dependents text;
BEGIN
    IF installed_view IS NULL OR installed_guard IS NULL THEN
        RAISE EXCEPTION 'Cannot remove account profile: view or guard is missing'
            USING ERRCODE = '0A000',
                  HINT = 'Drop what is left of public.skadia_account_profile and public.skadia_account_profile_guard() by hand. Nothing was changed.';
    END IF;

    -- Both objects were created by the upgrade, so their expected state needs
    -- no record: it is what the upgrade creates. The definitions are compared
    -- with copies that this server builds now from the text of the upgrade,
    -- which also holds after a server upgrade or a change of the owner.
    CREATE FUNCTION pg_temp.skadia_account_profile_guard_expected() RETURNS uuid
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

    CREATE TEMPORARY VIEW skadia_account_profile_expected AS
    SELECT u.timezone, u.height_cm
    FROM public.users AS u
    WHERE u.id = (SELECT public.skadia_account_profile_guard());

    SELECT CASE
        WHEN v.relkind <> 'v' OR v.relowner <> g.proowner
            THEN 'the owner'
        WHEN ARRAY(SELECT pg_catalog.unnest(v.reloptions) ORDER BY 1)
                 IS DISTINCT FROM ARRAY['security_barrier=true', 'security_invoker=false']
            THEN 'the options of the view'
        WHEN pg_catalog.pg_get_viewdef(v.oid)
                 IS DISTINCT FROM pg_catalog.pg_get_viewdef('pg_temp.skadia_account_profile_expected'::regclass)
            THEN 'the definition of the view'
        -- What was added to the view would be dropped with it.
        WHEN EXISTS (SELECT FROM pg_catalog.pg_rewrite AS r WHERE r.ev_class = v.oid AND r.rulename <> '_RETURN')
            THEN 'the rules of the view'
        WHEN EXISTS (SELECT FROM pg_catalog.pg_trigger AS t WHERE t.tgrelid = v.oid)
            THEN 'the triggers of the view'
        WHEN EXISTS (SELECT FROM pg_catalog.pg_attrdef AS d WHERE d.adrelid = v.oid)
            THEN 'the column defaults of the view'
        WHEN (g.prosrc, g.proconfig, g.prolang, g.prokind, g.prosecdef, g.proleakproof, g.proisstrict,
              g.proretset, g.provolatile, g.proparallel, g.prorettype, g.pronargs)
                 IS DISTINCT FROM
             (e.prosrc, e.proconfig, e.prolang, e.prokind, e.prosecdef, e.proleakproof, e.proisstrict,
              e.proretset, e.provolatile, e.proparallel, e.prorettype, e.pronargs)
            THEN 'the definition of the guard'
        -- Among the roles that do not own the objects, only the request role
        -- holds a privilege: the one the upgrade granted.
        WHEN ARRAY(SELECT (a.grantor, a.grantee, a.privilege_type, a.is_grantable)::text
                   FROM pg_catalog.aclexplode(v.relacl) AS a WHERE a.grantee <> v.relowner ORDER BY 1)
                 IS DISTINCT FROM ARRAY[(v.relowner, request_oid, 'SELECT', false)::text]
             OR EXISTS (SELECT FROM pg_catalog.pg_attribute AS att
                        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                        WHERE att.attrelid = v.oid AND a.grantee <> v.relowner)
            THEN 'the privileges on the view'
        WHEN ARRAY(SELECT (a.grantor, a.grantee, a.privilege_type, a.is_grantable)::text
                   FROM pg_catalog.aclexplode(g.proacl) AS a WHERE a.grantee <> g.proowner ORDER BY 1)
                 IS DISTINCT FROM ARRAY[(g.proowner, request_oid, 'EXECUTE', false)::text]
            THEN 'the privileges on the guard'
        END INTO changed
    FROM pg_catalog.pg_class AS v, pg_catalog.pg_proc AS g, pg_catalog.pg_proc AS e
    WHERE v.oid = installed_view AND g.oid = installed_guard
      AND e.oid = 'pg_temp.skadia_account_profile_guard_expected()'::regprocedure;

    DROP VIEW pg_temp.skadia_account_profile_expected;
    DROP FUNCTION pg_temp.skadia_account_profile_guard_expected();

    IF changed IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot remove account profile: % changed after the installation', changed
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('Installed state of public.skadia_account_profile and public.skadia_account_profile_guard(): one owner for both, the view options security_invoker=false and security_barrier=true, the definitions of the upgrade without a further rule, trigger or column default on the view, and no privilege for another role or PUBLIC except SELECT on the view and EXECUTE on the guard for role %I. Restore it or remove both objects by hand, then run the downgrade again. Nothing was changed.', request_role);
    END IF;

    -- Nothing foreign is dropped along. The view depends on the guard through
    -- its own rule; every other object that uses the view, its row type or
    -- the guard belongs to someone else.
    SELECT pg_catalog.string_agg(DISTINCT pg_catalog.pg_describe_object(d.classid, d.objid, 0), ', ')
    INTO dependents
    FROM pg_catalog.pg_depend AS d
    WHERE d.deptype = 'n'
      AND ((d.refclassid = 'pg_catalog.pg_class'::regclass AND d.refobjid = installed_view)
           OR (d.refclassid = 'pg_catalog.pg_proc'::regclass AND d.refobjid = installed_guard)
           OR (d.refclassid = 'pg_catalog.pg_type'::regclass AND d.refobjid IN (
                   SELECT pg_catalog.unnest(ARRAY[t.oid, t.typarray])
                   FROM pg_catalog.pg_type AS t WHERE t.typrelid = installed_view)))
      AND NOT (d.classid = 'pg_catalog.pg_rewrite'::regclass AND EXISTS (
                   SELECT FROM pg_catalog.pg_rewrite AS r WHERE r.oid = d.objid AND r.ev_class = installed_view));
    IF dependents IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot remove account profile: another object depends on it'
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('Drop or change what uses public.skadia_account_profile or public.skadia_account_profile_guard(): %s. Then run the downgrade again. Nothing was changed.', dependents);
    END IF;

    DROP VIEW public.skadia_account_profile RESTRICT;
    DROP FUNCTION public.skadia_account_profile_guard() RESTRICT;
END
$rollback$;
