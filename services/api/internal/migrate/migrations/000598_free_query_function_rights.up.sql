-- The role of the free queries gets the functions it needs. The other roles
-- have theirs through the group skadia_functions. The program sets the rights
-- after the migrations and at every start (internal/database/queryrights), so
-- that they include functions an extension brings later.
SET LOCAL search_path = skadia_rules, public, pg_temp;

CREATE VIEW function_roles AS
SELECT dbrole FROM identities
UNION SELECT rolname FROM legacy_roles WHERE rolname <> public.skadia_db_role('skadia_sql_agent');

CREATE FUNCTION install_function_roles() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
DECLARE r record; functions name := public.skadia_db_role('skadia_functions');
    marker text := 'Skadia database role for ' || current_database();
BEGIN
    IF to_regrole(quote_ident(functions)) IS NULL THEN
        EXECUTE format('CREATE ROLE %I NOLOGIN NOINHERIT',functions);
        EXECUTE format('COMMENT ON ROLE %I IS %L',functions,marker);
    END IF;
    -- The group carries rights on functions and nothing else, so belonging to
    -- it opens no table and no row.
    IF NOT EXISTS (SELECT FROM pg_roles g WHERE rolname=functions AND NOT
        (rolsuper OR rolcanlogin OR rolbypassrls OR rolreplication OR rolcreatedb OR rolcreaterole)
        AND shobj_description(oid,'pg_authid')=marker
        AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member=g.oid)
        AND NOT EXISTS (SELECT FROM pg_policy WHERE g.oid=ANY(polroles))
        AND NOT EXISTS (SELECT FROM pg_shdepend WHERE refclassid='pg_authid'::regclass AND refobjid=g.oid
            AND (classid='pg_database'::regclass OR dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
                AND (deptype='o' OR classid<>'pg_proc'::regclass))))
        OR pg_has_role(public.skadia_db_role('skadia_sql_agent'),functions,'MEMBER')
    THEN RAISE EXCEPTION 'Restore the role %: the original comment, no login, no memberships, no objects, row rules or rights on tables, schemas or the database, and not for the free queries.',functions; END IF;
    FOR r IN SELECT dbrole FROM function_roles WHERE NOT EXISTS (
        SELECT FROM pg_auth_members WHERE roleid=functions::regrole AND member=dbrole::regrole
            AND inherit_option AND NOT set_option AND NOT admin_option) LOOP
        EXECUTE format('GRANT %I TO %I WITH ADMIN FALSE, INHERIT TRUE, SET FALSE',functions,r.dbrole);
    END LOOP;
    -- Roles an operator added for this database need the functions as well.
    FOR r IN SELECT DISTINCT g.rolname FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles g ON g.oid=a.grantee
        WHERE d.datname=current_database() AND a.privilege_type='CONNECT' AND NOT g.rolsuper AND g.rolname<>functions
          AND g.oid NOT IN (SELECT member FROM pg_auth_members WHERE roleid=functions::regrole)
          AND NOT pg_has_role(public.skadia_db_role('skadia_sql_agent'),g.oid,'MEMBER') LOOP
        BEGIN
            EXECUTE format('GRANT %I TO %I WITH ADMIN FALSE, INHERIT TRUE, SET FALSE',functions,r.rolname);
        EXCEPTION WHEN insufficient_privilege THEN
            RAISE WARNING 'Grant the role % to % so that it can use the functions of the extensions.',functions,r.rolname;
        END;
    END LOOP;
END
$$;

-- The generated roles belong to this group and to no other role.
DO $$
DECLARE item record; revised text := pg_get_functiondef('skadia_rules.install_roles()'::regprocedure);
BEGIN
    FOR item IN SELECT * FROM (VALUES
        ('WHERE m.member=pg_roles.oid)',
         'WHERE m.member=pg_roles.oid AND (m.roleid IS DISTINCT FROM to_regrole(quote_ident(public.skadia_db_role(''skadia_functions'')))::oid
                OR m.admin_option OR m.set_option OR NOT m.inherit_option))'),
        ('names(''{account,tool_ro,tool_rw,maps}''));
    END IF;', 'names(''{account,tool_ro,tool_rw,maps}''));
    END IF;
    PERFORM install_function_roles();')
    ) AS change(old_text, new_text) LOOP
        IF strpos(revised,item.old_text)=0 THEN
            RAISE EXCEPTION 'Unexpected definition of skadia_rules.install_roles()';
        END IF;
        revised := replace(revised,item.old_text,item.new_text);
    END LOOP;
    EXECUTE revised;
END
$$;
SELECT install_roles();
