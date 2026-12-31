-- The owner takes back what the logins own before they go.
DO $$
DECLARE r record; owner name := (SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname='skadia_rules');
BEGIN
    FOR r IN SELECT l.dbrole FROM skadia_rules.logins l JOIN pg_roles p ON p.rolname=l.dbrole LOOP
        EXECUTE format('REASSIGN OWNED BY %I TO %I',r.dbrole,owner);
        EXECUTE format('DROP OWNED BY %I',r.dbrole);
        EXECUTE format('DROP ROLE %I',r.dbrole);
    END LOOP;
END
$$;

DELETE FROM skadia_rules.routine WHERE signature='public.skadia_start_problems(bigint,boolean)';
DROP FUNCTION public.skadia_start_problems(bigint,boolean);

DROP FUNCTION skadia_rules.install_logins();
CREATE OR REPLACE VIEW skadia_rules.function_roles AS
SELECT dbrole FROM skadia_rules.identities
UNION SELECT rolname FROM skadia_rules.legacy_roles WHERE rolname<>public.skadia_db_role('skadia_sql_agent');
DO $$
BEGIN
    EXECUTE replace(pg_get_functiondef('skadia_rules.install_function_roles()'::regprocedure),
        ' AND g.rolname NOT IN (SELECT dbrole FROM logins)','');
END
$$;
DROP VIEW skadia_rules.foreign_functions, skadia_rules.map_handover, skadia_rules.login_issues, skadia_rules.login_gaps,
    skadia_rules.login_roles, skadia_rules.login_rights, skadia_rules.logins;
ALTER TABLE skadia_rules.map_data DROP COLUMN owned;

ALTER FUNCTION public.skadia_lift_osm_metadata(bigint) SET search_path=pg_catalog;
DO $$
DECLARE f regprocedure;
BEGIN
    EXECUTE replace(pg_get_functiondef('skadia_rules.extras()'::regprocedure),
        'pg_catalog,skadia_rules,public,pg_temp','pg_catalog,public,skadia_rules,pg_temp');
    FOR f IN SELECT oid FROM pg_proc WHERE pronamespace='skadia_rules'::regnamespace
            AND proname NOT IN ('register_tables','install_roles','install_function_roles')
            AND proconfig @> ARRAY['search_path=pg_catalog, skadia_rules, public, pg_temp'] LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path=pg_catalog,public,skadia_rules,pg_temp',f);
    END LOOP;
END
$$;
