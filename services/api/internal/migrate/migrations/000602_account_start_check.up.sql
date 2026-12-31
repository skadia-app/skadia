-- What a server checks before it opens its connections with identities. The
-- installation of the access rules and this check share the conditions.

-- Functions, views and the event trigger the rules rely on. The installation
-- records them once per schema version. A difference shows a local change
-- until the next schema version, which records what it finds.
CREATE TABLE skadia_rules.definition (name text PRIMARY KEY, digest text NOT NULL);
ALTER TABLE skadia_rules.installation ADD COLUMN defined text;

CREATE VIEW skadia_rules.current_definitions AS
WITH owner AS (SELECT nspowner AS id FROM pg_namespace WHERE nspname='skadia_rules')
SELECT p.oid::regprocedure::text AS name,md5(concat_ws('|',pg_get_functiondef(p.oid),p.proowner=owner.id)) AS digest
FROM owner,pg_proc p
WHERE p.oid IN (SELECT to_regprocedure(signature) FROM skadia_rules.routine)
    OR p.pronamespace IN ('skadia_account'::regnamespace,'skadia_task'::regnamespace)
    OR p.pronamespace='public'::regnamespace AND p.proname='skadia_db_role'
UNION ALL
SELECT c.oid::regclass::text,md5(concat_ws('|',pg_get_viewdef(c.oid),c.reloptions,c.relowner=owner.id))
FROM owner,skadia_rules.existing_view v JOIN pg_class c ON c.oid=to_regclass(format('public.%I',v.rel))
UNION ALL
SELECT 'event trigger '||evtname,md5(concat_ws('|',evtevent,evtenabled,evttags,pg_get_functiondef(evtfoid)))
FROM pg_event_trigger WHERE evtname='skadia_map_ddl';

-- A new major version of the server may print a definition differently.
CREATE FUNCTION skadia_rules.defined_for() RETURNS text LANGUAGE sql STABLE
SET search_path=pg_catalog,pg_temp AS $$
    SELECT concat_ws('/',max(version),current_setting('server_version_num')::int/10000) FROM public.schema_migrations
$$;

CREATE FUNCTION skadia_rules.record_definitions() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
BEGIN
    IF (SELECT defined=defined_for() FROM installation) THEN RETURN; END IF;
    DELETE FROM definition;
    INSERT INTO definition SELECT name,digest FROM current_definitions;
    UPDATE installation SET defined=defined_for();
END
$$;

-- The generated roles belong to the group that carries rights on functions,
-- without the right to switch to it or to pass it on, and to no other role.
CREATE VIEW skadia_rules.function_members AS
SELECT oid,member FROM pg_auth_members
WHERE roleid=to_regrole(quote_ident(public.skadia_db_role('skadia_functions')))::oid
    AND inherit_option AND NOT set_option AND NOT admin_option;

CREATE VIEW skadia_rules.role_issues AS
SELECT i.dbrole FROM skadia_rules.identities i WHERE NOT EXISTS (SELECT FROM pg_roles r WHERE r.rolname=i.dbrole AND NOT
        (rolsuper OR rolcanlogin OR rolbypassrls OR rolreplication OR rolcreatedb OR rolcreaterole)
    AND shobj_description(r.oid,'pg_authid')='Skadia database role for '||current_database()
    AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE m.member=r.oid AND m.oid NOT IN (SELECT oid FROM skadia_rules.function_members))
    AND NOT EXISTS (SELECT FROM pg_class WHERE relowner=r.oid AND relpersistence<>'t'));

CREATE VIEW skadia_rules.missing_usage AS
SELECT i.dbrole,area FROM skadia_rules.identities i JOIN pg_roles r ON r.rolname=i.dbrole
CROSS JOIN LATERAL unnest(ARRAY['public',CASE WHEN i.task THEN 'skadia_task' ELSE 'skadia_account' END]
    ||CASE WHEN i.id IN ('account','tool_ro','tool_rw','maps') THEN ARRAY['dem'] END) area
WHERE i.id<>'unbound' AND NOT has_schema_privilege(r.oid,area,'USAGE');

-- A grant to PUBLIC reaches every role past its own grants.
CREATE VIEW skadia_rules.public_grants AS
SELECT DISTINCT c.oid::regclass::text AS rel FROM skadia_rules.application_relations c
CROSS JOIN LATERAL (SELECT c.relacl AS acl UNION ALL SELECT attacl FROM pg_attribute
    WHERE attrelid=c.oid AND attacl IS NOT NULL AND NOT attisdropped) g
WHERE c.relnamespace IN ('public'::regnamespace,'dem'::regnamespace,'skadia_account'::regnamespace,'skadia_task'::regnamespace)
    AND EXISTS (SELECT FROM aclexplode(g.acl) WHERE grantee=0)
    AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_class'::regclass AND d.objid=c.oid AND d.deptype='e');

CREATE FUNCTION skadia_rules.open_work(OUT pending text[],OUT stale text[],OUT finished boolean) LANGUAGE plpgsql STABLE
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
BEGIN
    pending := ARRAY(SELECT c.rel FROM class c LEFT JOIN applied a USING(rel)
        WHERE CASE WHEN to_regclass(c.rel) IS NULL THEN false
            ELSE a.wanted IS DISTINCT FROM wanted(c) OR a.actual IS DISTINCT FROM actual(c)
              OR EXISTS (SELECT FROM released x WHERE x.rel=c.rel) END
        ORDER BY (c.rel='users') DESC,c.guarded DESC,c.rel);
    stale := ARRAY(SELECT rel FROM applied EXCEPT SELECT rel FROM class WHERE to_regclass(rel) IS NOT NULL);
    finished := cardinality(pending)=0 AND cardinality(stale)=0 AND NOT EXISTS (TABLE released)
        AND coalesce((SELECT ready AND target=(SELECT max(version) FROM schema_migrations)
            AND auxiliary=auxiliary_state() AND defined=defined_for() FROM installation),false);
END
$$;

CREATE OR REPLACE FUNCTION skadia_rules.install_roles() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
DECLARE r record; marker text := 'Skadia database role for ' || current_database();
BEGIN
    FOR r IN SELECT * FROM identities LOOP
        IF to_regrole(r.dbrole) IS NULL THEN
            EXECUTE format('CREATE ROLE %I NOLOGIN NOINHERIT',r.dbrole);
            EXECUTE format('COMMENT ON ROLE %I IS %L',r.dbrole,marker);
        END IF;
        IF EXISTS (SELECT FROM role_issues WHERE dbrole=r.dbrole) THEN
            RAISE EXCEPTION 'Restore the registered role attributes and remove memberships and owned objects for %.',r.dbrole;
        END IF;
    END LOOP;
    FOR r IN SELECT dbrole,string_agg(quote_ident(area),', ' ORDER BY area) AS areas FROM missing_usage GROUP BY dbrole LOOP
        EXECUTE format('GRANT USAGE ON SCHEMA %s TO %I',r.areas,r.dbrole);
    END LOOP;
    PERFORM install_function_roles();
END
$$;

CREATE OR REPLACE PROCEDURE skadia_rules.apply_rules() LANGUAGE plpgsql AS $$
DECLARE work_rel text; tries int; work record;
BEGIN
    PERFORM skadia_rules.install_roles();
    SELECT * INTO work FROM skadia_rules.open_work();
    IF work.finished THEN RETURN; END IF;
    UPDATE skadia_rules.installation SET ready=false,target=(SELECT version FROM public.schema_migrations);
    COMMIT;
    FOREACH work_rel IN ARRAY work.pending||work.stale LOOP
        tries := 0;
        LOOP
            BEGIN
                PERFORM set_config('lock_timeout','200ms',true);
                IF work_rel=ANY(work.stale) THEN
                    PERFORM skadia_rules.withdraw(work_rel);
                    DELETE FROM skadia_rules.applied WHERE rel=work_rel;
                ELSE
                    PERFORM skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE c.rel=work_rel;
                END IF;
                EXIT;
            EXCEPTION WHEN lock_not_available OR deadlock_detected THEN
                tries := tries+1;
                IF tries>=100 THEN RAISE; END IF;
            END;
            COMMIT;
            PERFORM pg_sleep(0.05+0.1*random());
        END LOOP;
        COMMIT;
    END LOOP;
    PERFORM skadia_rules.extras();
    DELETE FROM skadia_rules.released;
    PERFORM skadia_rules.record_definitions();
    UPDATE skadia_rules.installation SET ready=true;
END
$$;

-- Everything that keeps a server of the given schema version from opening
-- connections with identities, or that its administrator should know. A newer
-- schema is fine while its own installation is complete. A caller holds the
-- migration lock, because a running installation is not a problem.
CREATE FUNCTION skadia_rules.start_problems(program bigint) RETURNS TABLE(stops boolean,problem text,advice text)
LANGUAGE plpgsql STABLE SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE
    stored bigint; broken boolean; work record; state record;
    setup constant text := 'Run "api setup" of the newest version that has used this database.';
BEGIN
    SELECT s.version,s.dirty INTO stored,broken FROM schema_migrations s ORDER BY s.version DESC LIMIT 1;
    IF broken OR stored IS NULL OR stored<program THEN
        RETURN QUERY SELECT true,format('The schema is at version %s%s, and this program needs version %s.',
            coalesce(stored,0),CASE WHEN broken THEN ' with a failed migration' ELSE '' END,program),setup;
        RETURN;
    END IF;
    SELECT * INTO work FROM open_work();
    SELECT i.ready AND i.target=stored AS complete,i.auxiliary IS NOT DISTINCT FROM auxiliary_state() AS same,
        i.defined IS NOT DISTINCT FROM defined_for() AS defined INTO state FROM installation i;
    RETURN QUERY
    SELECT true,'The access rules are not completely installed.',setup WHERE state.complete IS NOT TRUE OR NOT state.defined
    UNION ALL
    SELECT true,format('Tables are released for a schema change: %s.',string_agg(rel,', ' ORDER BY rel)),setup
        FROM released HAVING count(*)>0
    UNION ALL
    SELECT true,format('The rights of these tables differ from the installed ones: %s.',array_to_string(work.pending||work.stale,', ')),setup
        WHERE cardinality(work.pending||work.stale)>0
    UNION ALL
    SELECT true,'The rights of views or functions differ from the installed ones.',setup WHERE NOT state.same
    UNION ALL
    SELECT true,format('%s differs from its installed definition.',d.name),'Restore it from the migrations of this version.'
        FROM definition d LEFT JOIN current_definitions c USING (name) WHERE state.defined AND c.digest IS DISTINCT FROM d.digest
    UNION ALL
    SELECT true,format('Everyone has rights on %s.',string_agg(rel,', ' ORDER BY rel)),'Revoke the rights of PUBLIC on these objects.'
        FROM public_grants HAVING count(*)>0
    UNION ALL
    SELECT true,format('Role %s is missing or has additional rights.',dbrole),
        'Restore the registered role attributes and remove memberships and owned objects.' FROM role_issues
    UNION ALL
    SELECT true,format('Role %s cannot use the schema %s.',dbrole,area),setup FROM missing_usage
    UNION ALL
    SELECT true,format('These roles do not belong to the role %s: %s.',skadia_db_role('skadia_functions'),string_agg(dbrole,', ' ORDER BY dbrole)),setup
        FROM function_roles WHERE to_regrole(quote_ident(dbrole)) NOT IN (SELECT member FROM function_members) HAVING count(*)>0
    UNION ALL
    -- Map data in a table without a class, such as the copy an interrupted
    -- repair left, stays closed and does not affect the other tables.
    SELECT NOT (own.unknown AND (EXISTS (SELECT FROM pg_attribute WHERE attrelid=own.id AND attname='source_region' AND NOT attisdropped)
              OR EXISTS (SELECT FROM map_data m WHERE to_regclass(m.rel||'_repair')=own.id))),
        format('%s is not registered as expected and stays closed.',i.rel),
        i.advice||CASE WHEN own.unknown THEN ' If the program does not use it, move or remove the table.'
            WHEN i.advice LIKE 'Missing %' THEN ' Restore it from a backup or from the migrations.' ELSE '' END
        FROM registration_issues i CROSS JOIN LATERAL (SELECT id,id IS NOT NULL AND NOT EXISTS (
                SELECT FROM class c WHERE to_regclass(c.rel)=id) AS unknown
            FROM (SELECT CASE WHEN i.rel NOT LIKE '%(%' THEN to_regclass(i.rel) END AS id) named) own
    UNION ALL
    SELECT true,format('%s was closed when the access rules were installed.',c.rel),setup FROM class c
        WHERE c.blocked AND NOT EXISTS (SELECT FROM registration_issues i WHERE i.rel=c.rel);
END
$$;
