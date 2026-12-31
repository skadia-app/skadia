DROP FUNCTION skadia_rules.start_problems(bigint);

CREATE OR REPLACE FUNCTION skadia_rules.install_roles() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
DECLARE r record; marker text := 'Skadia database role for ' || current_database();
BEGIN
    FOR r IN SELECT * FROM identities LOOP
        IF to_regrole(r.dbrole) IS NULL THEN
            EXECUTE format('CREATE ROLE %I NOLOGIN NOINHERIT',r.dbrole);
            EXECUTE format('COMMENT ON ROLE %I IS %L',r.dbrole,marker);
        END IF;
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname=r.dbrole AND NOT
            (rolsuper OR rolcanlogin OR rolbypassrls OR rolreplication OR rolcreatedb OR rolcreaterole)
            AND shobj_description(oid,'pg_authid')=marker
            AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE m.member=pg_roles.oid AND (m.roleid IS DISTINCT FROM to_regrole(quote_ident(public.skadia_db_role('skadia_functions')))::oid
                OR m.admin_option OR m.set_option OR NOT m.inherit_option))
            AND NOT EXISTS (SELECT FROM pg_class WHERE relowner=pg_roles.oid AND relpersistence<>'t'))
        THEN RAISE EXCEPTION 'Restore the registered role attributes and remove memberships and owned objects for %.',r.dbrole; END IF;
        IF r.id='unbound' THEN CONTINUE; END IF;
        IF NOT has_schema_privilege(r.dbrole,'public','USAGE') OR NOT has_schema_privilege(
            r.dbrole,CASE WHEN r.task THEN 'skadia_task' ELSE 'skadia_account' END,'USAGE') THEN
            EXECUTE format('GRANT USAGE ON SCHEMA public, %I TO %I',
                CASE WHEN r.task THEN 'skadia_task' ELSE 'skadia_account' END,r.dbrole);
        END IF;
    END LOOP;
    IF EXISTS (SELECT FROM identities WHERE id IN ('account','tool_ro','tool_rw','maps')
        AND NOT has_schema_privilege(dbrole,'dem','USAGE')) THEN
        EXECUTE format('GRANT USAGE ON SCHEMA dem TO %s',names('{account,tool_ro,tool_rw,maps}'));
    END IF;
    PERFORM install_function_roles();
END
$$;

CREATE OR REPLACE PROCEDURE skadia_rules.apply_rules() LANGUAGE plpgsql AS $$
DECLARE work_rel text; tries int; pending text[]; stale text[];
BEGIN
    PERFORM skadia_rules.install_roles();
    pending := ARRAY(SELECT c.rel FROM skadia_rules.class c LEFT JOIN skadia_rules.applied a USING(rel)
        WHERE CASE WHEN skadia_rules.resolve_table(c.rel) IS NULL THEN false
            ELSE a.wanted IS DISTINCT FROM skadia_rules.wanted(c) OR a.actual IS DISTINCT FROM skadia_rules.actual(c)
              OR EXISTS (SELECT FROM skadia_rules.released x WHERE x.rel=c.rel) END
        ORDER BY (c.rel='users') DESC,c.guarded DESC,c.rel);
    stale := ARRAY(SELECT rel FROM skadia_rules.applied EXCEPT
        SELECT rel FROM skadia_rules.class WHERE skadia_rules.resolve_table(rel) IS NOT NULL);
    IF cardinality(pending)=0 AND cardinality(stale)=0 AND NOT EXISTS (TABLE skadia_rules.released)
        AND (SELECT ready AND target=(SELECT version FROM public.schema_migrations)
             AND auxiliary=skadia_rules.auxiliary_state() FROM skadia_rules.installation) THEN RETURN; END IF;
    UPDATE skadia_rules.installation SET ready=false,target=(SELECT version FROM public.schema_migrations);
    COMMIT;
    FOREACH work_rel IN ARRAY pending||stale LOOP
        tries := 0;
        LOOP
            BEGIN
                PERFORM set_config('lock_timeout','200ms',true);
                IF work_rel=ANY(stale) THEN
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
    UPDATE skadia_rules.installation SET ready=true;
END
$$;

DROP FUNCTION skadia_rules.open_work(), skadia_rules.record_definitions(), skadia_rules.defined_for();
DROP VIEW skadia_rules.current_definitions, skadia_rules.role_issues, skadia_rules.function_members, skadia_rules.missing_usage, skadia_rules.public_grants;
DROP TABLE skadia_rules.definition;
ALTER TABLE skadia_rules.installation DROP COLUMN defined;
