DROP EVENT TRIGGER skadia_map_ddl;
SET LOCAL search_path=pg_catalog,public,skadia_rules,pg_temp;
DO $$
DECLARE r record; roles text := names();
BEGIN
    FOR r IN SELECT DISTINCT polrelid FROM pg_policy WHERE polrelid IN (SELECT oid FROM application_relations)
        AND starts_with(polname,'sk_rule_') LOOP
        PERFORM clear_policies(r.polrelid);
    END LOOP;
    FOR r IN SELECT p.polname,p.polrelid FROM previous_policy x JOIN pg_policy p
        ON p.oid=x.policy AND p.polrelid=x.relation AND p.polroles=x.roles LOOP
        EXECUTE format('ALTER POLICY %I ON %s TO PUBLIC',r.polname,r.polrelid::regclass);
    END LOOP;
    FOR r IN SELECT relation FROM previous JOIN application_relations c ON c.oid=relation
        WHERE c.relrowsecurity AND NOT EXISTS (SELECT FROM pg_policy WHERE polrelid=relation) LOOP
        EXECUTE format('ALTER TABLE %s DISABLE ROW LEVEL SECURITY',r.relation::regclass);
    END LOOP;
    FOR r IN SELECT tgname,tgrelid FROM pg_trigger WHERE tgname IN ('skadia_account_guard','skadia_lock_only')
        AND tgrelid IN (SELECT oid FROM application_relations) LOOP
        EXECUTE format('DROP TRIGGER %I ON %s',r.tgname,r.tgrelid::regclass);
    END LOOP;
    FOR r IN SELECT rel FROM class WHERE kind='shared' LOOP
        EXECUTE format('DROP FUNCTION IF EXISTS skadia_rules.%I()','guard_'||r.rel);
    END LOOP;
    FOR r IN SELECT signature FROM previous_execute WHERE to_regprocedure(signature) IS NOT NULL LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO PUBLIC',r.signature::regprocedure);
    END LOOP;
    FOR r IN SELECT signature FROM routine WHERE to_regprocedure(signature) IS NOT NULL LOOP
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM %s',r.signature::regprocedure,roles);
    END LOOP;
    EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA public,dem FROM '||roles;
    EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA public,dem FROM '||roles;
    EXECUTE 'REVOKE USAGE ON SCHEMA public,dem FROM '||roles;
    DROP VIEW IF EXISTS public.skadia_accounts;
    DROP SCHEMA skadia_account,skadia_task CASCADE;
    EXECUTE 'DROP ROLE '||roles;
END
$$;
DELETE FROM routine WHERE signature LIKE 'skadia_task.%';
DROP FUNCTION apply_table(class), withdraw(text), resolve_table(text), record_state(class), account_rights(class), task_rights(class,boolean), actual(class),
    wanted(class), links(class,text,boolean), condition(class), install_guard(class), clear_policies(regclass),
    columns_of(regclass,name[]), reject_update(), auxiliary_state(), extras(), release(text[]), restore(),
    install_roles(), names(text[]), map_ddl();
DROP PROCEDURE apply_rules();
DROP VIEW owned_sequences, partition_grants, identities, legacy_roles;
DROP TABLE predicate_revision, installation, applied, released, previous, previous_policy, previous_execute;
