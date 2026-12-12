-- Restore legacy grants in this database only. Never change a legacy role's
-- login attributes or password, which another installation might still use.
DO $$
DECLARE
    base name;
    scoped name;
BEGIN
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_tiles', 'skadia_sql_agent'] LOOP
        scoped := public.skadia_db_role(base);
        PERFORM public.skadia_move_role_grants(scoped, base);
        EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM %I', current_database(), scoped);
        EXECUTE format('DROP ROLE %I', scoped);
    END LOOP;
    FOR base IN SELECT grantee FROM public.skadia_previous_connect LOOP
        EXECUTE format('GRANT CONNECT ON DATABASE %I TO %s', current_database(),
                       CASE WHEN base = 'PUBLIC' THEN 'PUBLIC' ELSE quote_ident(base) END);
    END LOOP;
    -- On a fresh cluster these roles were only temporary grant targets.
    -- Enabling them automatically would affect every database in the cluster.
    IF NOT (SELECT bool_and(rolcanlogin AND has_database_privilege(oid, current_database(), 'CONNECT'))
            FROM pg_roles WHERE rolname IN ('skadia_readonly', 'skadia_tiles'))
       OR NOT pg_has_role('skadia_readonly', 'skadia_sql_agent', 'MEMBER') THEN
        RAISE WARNING 'Legacy logins require manual provisioning on a dedicated cluster before starting the older API. See Migration Notes.';
    END IF;
END
$$;

DROP TABLE public.skadia_previous_connect;
DROP FUNCTION public.skadia_move_role_grants(name, name);
DROP FUNCTION public.skadia_db_role(text, text);
