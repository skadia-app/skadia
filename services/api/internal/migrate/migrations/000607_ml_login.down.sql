DROP TRIGGER IF EXISTS skadia_lock_only ON user_files;
DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT rolname FROM pg_roles WHERE rolname IN (public.skadia_db_role('skadia_ml'),public.skadia_db_role('sk_task_ml')) LOOP
        -- An owner that is not a superuser needs the rights of a role to drop them.
        EXECUTE format('GRANT %I TO CURRENT_USER WITH INHERIT TRUE',r.rolname);
        EXECUTE format('DROP OWNED BY %I',r.rolname);
        EXECUTE format('DROP ROLE %I',r.rolname);
    END LOOP;
    EXECUTE replace(pg_get_functiondef('skadia_rules.task_rights(skadia_rules.class,boolean)'::regprocedure),
        $q$lockers := concat_ws(',',lockers,quote_literal(p.dbrole),(SELECT quote_literal(l.dbrole) FROM logins l WHERE l.id=p.task));$q$,
        $q$lockers := concat_ws(',',lockers,quote_literal(p.dbrole));$q$);
END
$$;

CREATE OR REPLACE VIEW skadia_rules.login_issues AS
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
CREATE OR REPLACE VIEW skadia_rules.login_rights AS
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
CREATE OR REPLACE VIEW skadia_rules.login_gaps AS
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

CREATE OR REPLACE VIEW skadia_rules.login_roles AS
SELECT l.dbrole,i.dbrole AS assumes FROM skadia_rules.logins l
JOIN skadia_rules.identities i ON l.id='api' OR i.id='maps';
CREATE OR REPLACE VIEW skadia_rules.logins AS
SELECT id,public.skadia_db_role('skadia_'||id) AS dbrole FROM unnest(ARRAY['api','mapwork']) id;

UPDATE skadia_rules.existing_view SET readers=array_remove(readers,'ml') WHERE 'ml'=ANY(readers);
UPDATE skadia_rules.routine SET callers=array_remove(callers,'ml') WHERE 'ml'=ANY(callers);
DELETE FROM skadia_rules.purpose WHERE task='ml';
