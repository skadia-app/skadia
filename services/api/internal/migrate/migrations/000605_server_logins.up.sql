-- The functions of the rules look up a name in their own schema first and
-- among the temporary objects of a session last.
DO $$
DECLARE f regprocedure; revised text; known constant text := 'pg_catalog,public,skadia_rules,pg_temp';
BEGIN
    FOR f IN SELECT oid FROM pg_proc WHERE pronamespace='skadia_rules'::regnamespace
            AND proconfig @> ARRAY['search_path=pg_catalog, public, skadia_rules, pg_temp'] LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path=pg_catalog,skadia_rules,public,pg_temp',f);
    END LOOP;
    revised := pg_get_functiondef('skadia_rules.extras()'::regprocedure);
    IF strpos(revised,known)=0 THEN
        RAISE EXCEPTION 'Unexpected definition of skadia_rules.extras()';
    END IF;
    EXECUTE replace(revised,known,'pg_catalog,skadia_rules,public,pg_temp');
END
$$;
ALTER FUNCTION public.skadia_lift_osm_metadata(bigint) SET search_path=pg_catalog,pg_temp;

-- Logins of their own for the server processes: one for requests and jobs,
-- one for the work on the structure of the map data. An installation gets
-- them only when its setup asks for them with install_logins().

-- The one list of these logins. The roles they may assume are in identities.
CREATE VIEW skadia_rules.logins AS
SELECT id,public.skadia_db_role('skadia_'||id) AS dbrole FROM unnest(ARRAY['api','mapwork']) id;

-- Only the owner adds code to the database. The logins of the server and map
-- work create schemas, tables and their parts, and no temporary object with a
-- name that already belongs to a relation or type.
CREATE OR REPLACE FUNCTION skadia_rules.map_ddl() RETURNS event_trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
BEGIN
    IF session_user NOT IN (SELECT dbrole FROM logins)
        AND current_setting('role')<>skadia_db_role('sk_task_maps') THEN RETURN; END IF;
    IF EXISTS (SELECT FROM pg_event_trigger_ddl_commands() c WHERE command_tag NOT IN ('GRANT','REVOKE','COMMENT') AND (
        object_type NOT IN ('schema','table','index','sequence','table column','table constraint')
        OR schema_name='pg_temp' AND EXISTS (
            SELECT FROM pg_class own WHERE c.classid='pg_class'::regclass AND own.oid=c.objid AND own.relname IN (
                SELECT relname FROM pg_class WHERE relnamespace IN (SELECT oid FROM application_schemas UNION SELECT 'pg_catalog'::regnamespace)
                UNION ALL SELECT typname FROM pg_type WHERE typnamespace IN (SELECT oid FROM application_schemas UNION SELECT 'pg_catalog'::regnamespace))))) THEN
        RAISE insufficient_privilege;
    END IF;
END
$$;
INSERT INTO skadia_rules.routine VALUES ('skadia_rules.map_ddl()', '{}');

-- Imports and repairs replace these tables, so the map login owns them.
ALTER TABLE skadia_rules.map_data ADD COLUMN owned boolean NOT NULL DEFAULT false;
UPDATE skadia_rules.map_data SET owned=true WHERE rel='dem.raster_tiles'
    OR starts_with(rel,'osm_') AND rel NOT IN ('osm_country_boundary_sources','osm_import_regions');

-- The rights a login has besides its roles. Reading damaged pages belongs to
-- the repair of map tables and needs a setup login that may pass it on.
CREATE VIEW skadia_rules.login_rights AS
SELECT l.dbrole,g.privilege,g.kind,g.target,o.classid,o.objid,g.kind<>'PARAMETER' AS needed,
    CASE g.kind WHEN 'DATABASE' THEN has_database_privilege(r.oid,o.objid,g.privilege)
        WHEN 'SCHEMA' THEN has_schema_privilege(r.oid,o.objid,g.privilege)
        WHEN 'FUNCTION' THEN has_function_privilege(r.oid,o.objid,g.privilege)
        ELSE has_parameter_privilege(r.oid,g.target,g.privilege)
            OR NOT has_parameter_privilege(n.nspowner,g.target,g.privilege||' WITH GRANT OPTION') END AS held
FROM skadia_rules.logins l JOIN pg_roles r ON r.rolname=l.dbrole
JOIN pg_namespace n ON n.nspname='skadia_rules'
JOIN (VALUES ('api','CONNECT','DATABASE',current_database()::text),
    ('api','USAGE','SCHEMA','public'),
    ('api','EXECUTE','FUNCTION','public.skadia_start_problems(bigint,boolean)'),
    ('mapwork','CONNECT','DATABASE',current_database()),
    ('mapwork','CREATE','DATABASE',current_database()),
    ('mapwork','USAGE','SCHEMA','public'),('mapwork','CREATE','SCHEMA','public'),
    ('mapwork','USAGE','SCHEMA','dem'),('mapwork','CREATE','SCHEMA','dem'),
    ('mapwork','EXECUTE','FUNCTION','pg_catalog.set_config(text,text,boolean)'),
    ('mapwork','SET','PARAMETER','zero_damaged_pages')) g(id,privilege,kind,target) USING (id)
CROSS JOIN LATERAL (
    SELECT 'pg_database'::regclass AS classid,d.oid AS objid FROM pg_database d WHERE g.kind='DATABASE' AND d.datname=g.target
    UNION ALL SELECT 'pg_namespace'::regclass,s.oid FROM pg_namespace s WHERE g.kind='SCHEMA' AND s.nspname=g.target
    UNION ALL SELECT 'pg_proc'::regclass,to_regprocedure(g.target)::oid WHERE g.kind='FUNCTION'
    UNION ALL SELECT 'pg_parameter_acl'::regclass,(SELECT p.oid FROM pg_parameter_acl p WHERE p.parname=g.target) WHERE g.kind='PARAMETER') o;

-- The roles a login assumes. It has none of their rights before that.
CREATE VIEW skadia_rules.login_roles AS
SELECT l.dbrole,i.dbrole AS assumes FROM skadia_rules.logins l
JOIN skadia_rules.identities i ON l.id='api' OR i.id='maps';

-- Map work also builds tables and indexes before it assumes a role, with
-- functions that only the group for functions may run. The other login needs
-- none of them, so the group must not take it for a role of an operator.
CREATE OR REPLACE VIEW skadia_rules.function_roles AS
SELECT dbrole FROM skadia_rules.identities
UNION SELECT rolname FROM skadia_rules.legacy_roles WHERE rolname<>public.skadia_db_role('skadia_sql_agent')
UNION SELECT l.dbrole FROM skadia_rules.logins l JOIN pg_roles r ON r.rolname=l.dbrole WHERE l.id='mapwork';

DO $$
DECLARE known constant text := 'AND g.rolname<>functions';
    revised text := pg_get_functiondef('skadia_rules.install_function_roles()'::regprocedure);
BEGIN
    IF strpos(revised,known)=0 THEN
        RAISE EXCEPTION 'Unexpected definition of skadia_rules.install_function_roles()';
    END IF;
    EXECUTE replace(revised,known,known||' AND g.rolname NOT IN (SELECT dbrole FROM logins)');
END
$$;

-- What a login lacks, as the statement that grants it. The owner of the
-- rules needs the rights of a login to see and end its sessions and to
-- change the tables it owns.
CREATE VIEW skadia_rules.login_gaps AS
SELECT format('GRANT %I TO %I WITH INHERIT FALSE, SET TRUE',w.assumes,w.dbrole) AS command,true AS needed
FROM skadia_rules.login_roles w WHERE NOT EXISTS (SELECT FROM pg_auth_members m
    WHERE m.member=to_regrole(w.dbrole) AND m.roleid=to_regrole(w.assumes) AND m.set_option)
UNION ALL
SELECT format('GRANT %I TO %I WITH INHERIT TRUE, SET TRUE',l.dbrole,pg_get_userbyid(n.nspowner)),false
FROM skadia_rules.logins l JOIN pg_namespace n ON n.nspname='skadia_rules' WHERE NOT EXISTS (SELECT FROM pg_auth_members m
    WHERE m.roleid=to_regrole(l.dbrole) AND m.member=n.nspowner AND m.inherit_option AND m.set_option)
UNION ALL
SELECT format('GRANT %s ON %s %s TO %I',privilege,kind,CASE WHEN kind='DATABASE' THEN quote_ident(target) ELSE target END,dbrole),needed
FROM skadia_rules.login_rights WHERE NOT held;

-- Logins that are missing or have more than their list. The setup does not
-- take away what somebody else has given them.
CREATE VIEW skadia_rules.login_issues AS
SELECT l.dbrole FROM skadia_rules.logins l LEFT JOIN pg_roles r ON r.rolname=l.dbrole
WHERE r.oid IS NULL OR NOT r.rolcanlogin
    OR r.rolinherit OR r.rolsuper OR r.rolbypassrls OR r.rolreplication OR r.rolcreatedb OR r.rolcreaterole
    OR shobj_description(r.oid,'pg_authid') IS DISTINCT FROM 'Skadia database role for '||current_database()
    OR EXISTS (SELECT FROM pg_auth_members m WHERE m.member=r.oid
        AND (l.id<>'mapwork' OR m.oid NOT IN (SELECT oid FROM skadia_rules.function_members))
        AND (m.admin_option OR m.inherit_option OR NOT EXISTS (SELECT FROM skadia_rules.login_roles w WHERE w.dbrole=l.dbrole AND to_regrole(w.assumes)=m.roleid)))
    OR EXISTS (SELECT FROM pg_shdepend d WHERE d.refclassid='pg_authid'::regclass AND d.refobjid=r.oid
        AND d.dbid IN (0,(SELECT oid FROM pg_database WHERE datname=current_database()))
        AND CASE d.deptype WHEN 'a' THEN NOT EXISTS (SELECT FROM skadia_rules.login_rights g
                WHERE g.dbrole=l.dbrole AND g.classid=d.classid AND g.objid=d.objid)
                OR EXISTS (SELECT FROM aclexplode(CASE d.classid
                        WHEN 'pg_database'::regclass THEN (SELECT datacl FROM pg_database WHERE oid=d.objid)
                        WHEN 'pg_namespace'::regclass THEN (SELECT nspacl FROM pg_namespace WHERE oid=d.objid)
                        WHEN 'pg_proc'::regclass THEN (SELECT proacl FROM pg_proc WHERE oid=d.objid)
                        WHEN 'pg_parameter_acl'::regclass THEN (SELECT paracl FROM pg_parameter_acl WHERE oid=d.objid) END) a
                    WHERE a.grantee=r.oid AND (a.is_grantable OR NOT EXISTS (SELECT FROM skadia_rules.login_rights g
                        WHERE g.dbrole=l.dbrole AND g.classid=d.classid AND g.objid=d.objid AND g.privilege=a.privilege_type)))
            WHEN 'o' THEN l.id='api' OR d.classid='pg_class'::regclass AND EXISTS (SELECT FROM skadia_rules.class c
                LEFT JOIN skadia_rules.map_data m USING (rel) WHERE to_regclass(c.rel)=d.objid AND m.owned IS NOT TRUE)
            ELSE false END);

-- What still has to change hands: the map tables, and what interrupted
-- imports and repairs left behind, that is a copy of a map table or a schema
-- with one. Schemas come first, because the new owner of a table needs its
-- schema.
CREATE VIEW skadia_rules.map_handover AS
WITH work AS (
    SELECT n.oid FROM pg_namespace n WHERE starts_with(n.nspname,'staging_') AND EXISTS (
        SELECT FROM pg_class c JOIN skadia_rules.map_data m ON m.rel=c.relname WHERE m.owned AND c.relnamespace=n.oid AND c.relkind IN ('r','p'))
)
SELECT format('ALTER TABLE %s OWNER TO %I',c.oid::regclass,l.dbrole) AS command,m.rel,m.owned IS TRUE AS needed
FROM skadia_rules.logins l CROSS JOIN pg_class c LEFT JOIN skadia_rules.map_data m ON to_regclass(m.rel)=c.oid
WHERE l.id='mapwork' AND c.relkind IN ('r','p') AND c.relowner IS DISTINCT FROM to_regrole(l.dbrole)
    AND (m.owned OR c.relnamespace IN (SELECT oid FROM work) OR c.relname ~ '_repair$' AND EXISTS (
        SELECT FROM skadia_rules.map_data copy WHERE copy.owned AND to_regclass(copy.rel||'_repair')=c.oid))
UNION ALL
SELECT format('ALTER SCHEMA %I OWNER TO %I',n.nspname,l.dbrole),NULL,false
FROM skadia_rules.logins l CROSS JOIN pg_namespace n WHERE l.id='mapwork' AND n.oid IN (SELECT oid FROM work)
    AND n.nspowner IS DISTINCT FROM to_regrole(l.dbrole)
ORDER BY 1;

-- Functions of the application with the rights of their owner that another
-- login has created. Some belong to a role of this installation on purpose.
CREATE VIEW skadia_rules.foreign_functions AS
SELECT p.oid::regprocedure::text AS name FROM pg_proc p WHERE p.prosecdef
    AND (p.pronamespace IN ('skadia_rules'::regnamespace,'skadia_account'::regnamespace,'skadia_task'::regnamespace)
        OR p.oid IN (SELECT to_regprocedure(signature) FROM skadia_rules.routine))
    AND p.proowner<>(SELECT nspowner FROM pg_namespace WHERE nspname='skadia_rules')
    AND shobj_description(p.proowner,'pg_authid') IS DISTINCT FROM 'Skadia database role for '||current_database();

-- Creates the logins without passwords and gives them their rights. The
-- setup calls this under the migration lock and applies the rules afterwards.
CREATE FUNCTION skadia_rules.install_logins() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
DECLARE r record; names text; same boolean; owner name := (SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname='skadia_rules');
BEGIN
    IF current_user<>owner THEN
        RAISE EXCEPTION 'Set up the logins of the server as %, the owner of this installation.',owner;
    END IF;
    SELECT string_agg(name,', ' ORDER BY name) INTO names FROM foreign_functions;
    IF names IS NOT NULL THEN
        RAISE EXCEPTION 'These functions have to belong to %: %.',owner,names;
    END IF;
    FOR r IN SELECT * FROM logins WHERE to_regrole(dbrole) IS NULL LOOP
        EXECUTE format('CREATE ROLE %I LOGIN NOINHERIT',r.dbrole);
        EXECUTE format('COMMENT ON ROLE %I IS %L',r.dbrole,'Skadia database role for '||current_database());
    END LOOP;
    PERFORM install_roles();
    SELECT string_agg(dbrole,', ' ORDER BY dbrole) INTO names FROM login_issues;
    IF names IS NOT NULL THEN
        RAISE EXCEPTION 'Restore the attributes and remove additional memberships, rights and objects of %.',names;
    END IF;
    -- The right to the start check belongs to the installation. The rules would
    -- grant the rights on every function again, also on those of other roles,
    -- which an owner without the rights of a superuser may not change.
    SELECT auxiliary=auxiliary_state() INTO same FROM installation;
    FOR r IN SELECT * FROM login_gaps LOOP
        EXECUTE r.command;
    END LOOP;
    IF same THEN UPDATE installation SET auxiliary=auxiliary_state() WHERE auxiliary<>auxiliary_state(); END IF;
    SELECT string_agg(command,'; ') INTO names FROM login_gaps WHERE needed;
    IF names IS NOT NULL THEN
        RAISE EXCEPTION 'An administrator of the database server has to run: %.',names;
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION public.skadia_server_logins() RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT current_user::text UNION SELECT session_user::text
    UNION SELECT l.dbrole::text FROM skadia_rules.logins l JOIN pg_roles r ON r.rolname = l.dbrole
$$;

-- The writer can be any login of the server. A session whose state this
-- function may not see can be the one of the writer.
CREATE OR REPLACE FUNCTION public.skadia_writer_gone(writer_role text, writer_addr inet) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT writer_role IN (SELECT public.skadia_server_logins()) AND NOT EXISTS (
        SELECT FROM pg_stat_activity a
        WHERE a.datname = current_database() AND a.usename = writer_role AND (a.backend_type IS NULL
          OR a.backend_type = 'client backend' AND a.client_addr IS NOT DISTINCT FROM writer_addr
          AND NOT starts_with(coalesce(a.application_name, ''), 'skadia-api:')))
$$;

-- The start check for a server without the login of the owner, and the only
-- thing its login may do without assuming a role. Such a server cannot set
-- anything up, so it also learns whether the setup fits its settings.
CREATE FUNCTION public.skadia_start_problems(program bigint, dev_auth boolean) RETURNS TABLE(stops boolean,problem text,advice text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
DECLARE setup constant text := 'Run "api setup" with the settings of this server.';
BEGIN
    RETURN QUERY
    SELECT true,format('The database is in maintenance mode since %s: %s.',f.set_at,f.value),
        'Complete the storage migration or see docs for recovery steps.'
        FROM system_flags f WHERE f.key='maintenance_mode' AND f.expires_at>now()
    UNION ALL
    SELECT p.stops,p.problem,p.advice FROM start_problems(program) p
    UNION ALL
    SELECT true,format('Login %s is missing or has additional rights.',i.dbrole),
        'Restore its attributes, remove additional memberships, rights and objects, and run "api setup".' FROM login_issues i
    UNION ALL
    SELECT g.needed,format('A right is missing: %s.',g.command),setup FROM login_gaps g
    UNION ALL
    SELECT true,format('These map tables do not belong to the login for map data: %s.',string_agg(h.rel,', ' ORDER BY h.rel)),setup
        FROM map_handover h WHERE h.needed HAVING count(*)>0
    UNION ALL
    SELECT true,format('These functions do not belong to the owner of the installation: %s.',string_agg(f.name,', ' ORDER BY f.name)),
        'Give them to the owner of the schema skadia_rules.' FROM foreign_functions f HAVING count(*)>0
    UNION ALL
    SELECT false,format('The sessions of these logins cannot be read, so their abandoned work is not ended: %s.',string_agg(s.login,', ' ORDER BY s.login)),
        setup FROM skadia_server_logins() s(login)
        WHERE NOT pg_has_role(current_user,s.login,'USAGE') AND NOT pg_has_role(current_user,'pg_read_all_stats','USAGE') HAVING count(*)>0
    UNION ALL
    SELECT true,CASE WHEN dev_auth THEN 'The development account is missing or not active, and this server signs in with it.'
        ELSE 'The development account is active, and this server does not use it.' END,setup
        FROM (SELECT EXISTS (SELECT FROM users u WHERE u.id='00000000-0000-0000-0000-000000000001'
                AND u.is_active AND u.is_admin AND u.deleted_at IS NULL) AS ready,
            EXISTS (SELECT FROM users u WHERE u.id='00000000-0000-0000-0000-000000000001' AND u.username='dev' AND u.email='dev@localhost'
                AND u.is_active AND u.deleted_at IS NULL AND coalesce(u.password_hash,'')='' AND u.last_login_at IS NULL
                AND NOT EXISTS (SELECT FROM oauth_connections o WHERE o.user_id=u.id)) AS placeholder) dev
        WHERE CASE WHEN dev_auth THEN NOT dev.ready ELSE dev.placeholder END;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_start_problems(bigint,boolean) FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('public.skadia_start_problems(bigint,boolean)', '{}');
