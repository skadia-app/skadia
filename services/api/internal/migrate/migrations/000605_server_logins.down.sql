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

DELETE FROM skadia_rules.routine WHERE signature IN ('public.skadia_start_problems(bigint,boolean)','skadia_rules.map_ddl()');
DROP FUNCTION public.skadia_start_problems(bigint,boolean);

CREATE OR REPLACE FUNCTION public.skadia_writer_gone(writer_role text, writer_addr inet) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT writer_role = session_user::text AND NOT EXISTS (
        SELECT FROM pg_stat_activity a
        WHERE a.datname = current_database() AND a.backend_type = 'client backend'
          AND a.usename = session_user
          AND a.client_addr IS NOT DISTINCT FROM writer_addr
          AND NOT starts_with(coalesce(a.application_name, ''), 'skadia-api:'))
$$;

CREATE OR REPLACE FUNCTION public.skadia_server_logins() RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT current_user::text UNION SELECT session_user::text
$$;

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
DROP EVENT TRIGGER skadia_map_ddl;
DROP FUNCTION skadia_rules.map_ddl();
CREATE FUNCTION skadia_rules.map_ddl() RETURNS event_trigger LANGUAGE plpgsql
SET search_path=pg_catalog,pg_temp AS $$
BEGIN
    IF current_user<>public.skadia_db_role('sk_task_maps') AND
        session_user<>public.skadia_db_role('skadia_mapwork') THEN RETURN; END IF;
    IF EXISTS (SELECT FROM pg_event_trigger_ddl_commands()
        WHERE schema_name IN ('public','dem','skadia_account','skadia_task','skadia_rules')
        AND command_tag NOT IN ('GRANT','REVOKE','COMMENT')
        AND object_type NOT IN ('table','index','sequence','table column','table constraint')) THEN
        RAISE insufficient_privilege;
    END IF;
END
$$;
CREATE EVENT TRIGGER skadia_map_ddl ON ddl_command_end EXECUTE FUNCTION skadia_rules.map_ddl();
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
