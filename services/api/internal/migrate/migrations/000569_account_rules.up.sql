CREATE SCHEMA skadia_account;
CREATE SCHEMA skadia_task;
REVOKE ALL ON SCHEMA skadia_account, skadia_task FROM PUBLIC;
SET LOCAL search_path = skadia_rules, public, pg_temp;

CREATE TABLE installation (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    target bigint NOT NULL, ready boolean NOT NULL DEFAULT false, auxiliary text
);
INSERT INTO installation(target) SELECT max(version) FROM public.schema_migrations;
-- A change to the application's predicates ships with a migration.
CREATE TABLE predicate_revision (digest text PRIMARY KEY);
INSERT INTO predicate_revision VALUES ('789cf843fbf8b15a9a84415f6e92fd81');
CREATE TABLE applied (rel text PRIMARY KEY, wanted text NOT NULL, actual text NOT NULL);
CREATE TABLE released (rel text PRIMARY KEY);
-- Rollback tracks tables by identity across renames.
CREATE TABLE previous (relation oid PRIMARY KEY);
CREATE TABLE previous_execute AS SELECT signature FROM routine JOIN pg_proc ON oid=to_regprocedure(signature)
WHERE EXISTS (SELECT FROM aclexplode(coalesce(proacl,acldefault('f',proowner))) WHERE grantee=0);

CREATE VIEW identities AS
SELECT id, public.skadia_db_role('skadia_' || id) AS dbrole, false AS task
FROM unnest(ARRAY['account','tool_rw','tool_ro','unbound']) id
UNION SELECT task, public.skadia_db_role('sk_task_' || task),true FROM purpose;

CREATE FUNCTION names(ids text[] DEFAULT NULL) RETURNS text LANGUAGE sql STABLE
SET search_path=pg_catalog,skadia_rules,pg_temp AS $$
    SELECT string_agg(quote_ident(dbrole),', ' ORDER BY id) FROM identities WHERE ids IS NULL OR id=ANY(ids)
$$;

CREATE FUNCTION install_roles() RETURNS void LANGUAGE plpgsql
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
            AND NOT EXISTS (SELECT FROM pg_auth_members m WHERE m.member=pg_roles.oid)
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
END
$$;

-- An invoker check keeps self-references and circular references out of
-- policy expansion. The caller must be able to see the referenced row.
CREATE FUNCTION skadia_account.visible_row(parent regclass, col name, key anyelement)
RETURNS boolean LANGUAGE plpgsql STABLE STRICT SET search_path=pg_catalog,public,pg_temp AS $$
DECLARE visible boolean;
BEGIN
    EXECUTE format('SELECT EXISTS (SELECT FROM %s WHERE %I=$1)',parent,col) INTO visible USING key;
    RETURN visible;
END
$$;

CREATE FUNCTION columns_of(tab regclass, hidden name[]) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT string_agg(quote_ident(attname),', ' ORDER BY attnum)
    FROM pg_attribute WHERE attrelid=tab AND attnum>0 AND NOT attisdropped AND attname<>ALL(hidden)
$$;

-- Build a predicate for each account reference. Composite keys compare
-- every component, including the partition key of a time series.
CREATE FUNCTION links(r skadia_rules.class, alias_name text, primary_link boolean)
RETURNS text LANGUAGE sql STABLE SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
    SELECT string_agg(CASE
        WHEN primary_link THEN format('EXISTS (SELECT FROM %s p WHERE %s)',target,match)
        WHEN cardinality(conkey)=1 AND r.kind<>'series' THEN
            format('(%1$I.%2$I IS NULL OR skadia_account.visible_row(%3$L,%4$L,%1$I.%2$I))',alias_name,col,target,key)
        ELSE format('(%s OR EXISTS (SELECT FROM %s p WHERE %s%s))',missing,target,match,
            CASE WHEN r.kind='series' THEN ' AND p.user_id=NULLIF(current_setting(''app.current_user_id'',true),'''')::uuid' ELSE '' END)
        END, ' AND ' ORDER BY conname)
    FROM (
        SELECT f.conname,f.conkey,a.attname col,b.attname key,
            CASE WHEN c.guarded THEN 'skadia_account.' ELSE 'public.' END || quote_ident(c.rel) target,
            (SELECT string_agg(format('p.%I=%I.%I',y.attname,alias_name,x.attname),' AND ' ORDER BY i)
             FROM generate_subscripts(f.conkey,1) i JOIN pg_attribute x ON x.attrelid=f.conrelid AND x.attnum=f.conkey[i]
             JOIN pg_attribute y ON y.attrelid=f.confrelid AND y.attnum=f.confkey[i]) match,
            (SELECT string_agg(format('%I.%I IS NULL',alias_name,x.attname),' OR ' ORDER BY x.attnum)
             FROM pg_attribute x WHERE x.attrelid=f.conrelid AND x.attnum=ANY(f.conkey)) missing
        FROM application_foreign_keys f JOIN class c ON to_regclass(c.rel)=f.confrelid
        JOIN pg_attribute a ON a.attrelid=f.conrelid AND a.attnum=f.conkey[1]
        JOIN pg_attribute b ON b.attrelid=f.confrelid AND b.attnum=f.confkey[1]
        WHERE f.conrelid=r.rel::regclass AND c.kind IN ('own','parent','mixed','series')
          AND cardinality(c.directory)=0 AND (c.rel<>r.rel OR cardinality(f.conkey)=1)
          AND (r.parent IS NOT NULL AND c.rel=r.parent AND a.attname=r.col)=primary_link
    ) refs
$$;

CREATE FUNCTION condition(r skadia_rules.class) RETURNS text LANGUAGE plpgsql STABLE
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE
    me text := $me$(SELECT NULLIF(current_setting('app.current_user_id',true),'')::uuid)$me$;
    owner_type regtype;
BEGIN
    IF r.kind='shared' THEN RETURN r.predicates->>'read'; END IF;
    IF r.kind='parent' THEN RETURN links(r,r.rel,true); END IF;
    IF r.kind='series' AND r.parent IS NOT NULL THEN
        RETURN format('EXISTS (SELECT FROM public.%I p WHERE p.id=t.%I AND p.user_id=%s)',r.parent,r.col,me);
    END IF;
    SELECT atttypid INTO STRICT owner_type FROM pg_attribute WHERE attrelid=r.rel::regclass AND attname=r.col;
    me := format('NULLIF(%I = %s::%s,false) IS NOT NULL',r.col,me,owner_type);
    IF r.kind='series' THEN
        me := concat_ws(' AND ',me,links(r,'t',false));
        IF r.activity_key IS NOT NULL THEN
            me := me || format($q$ AND EXISTS (SELECT FROM public.activities p WHERE p.id=t.%I
                AND p.user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid)$q$,r.activity_key);
        END IF;
    END IF;
    RETURN me;
END
$$;

-- The view controls visibility. A write must also be authorized on both
-- versions of the row, including the scope attached to its new version.
CREATE FUNCTION install_guard(r skadia_rules.class) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $fn$
DECLARE
    j jsonb := r.predicates;
    initial text; immutable text; opening text; proc text := format('skadia_rules.%I()', 'guard_'||r.rel);
    append_only boolean := coalesce((j->>'append')::boolean,false);
    write_rule text := j->>'write';
    open_rule text := coalesce(j->>'open',write_rule);
BEGIN
    SELECT string_agg(format('NEW.%1$I IS DISTINCT FROM OLD.%1$I',attname) ||
            CASE WHEN j->'once' ? attname::text THEN format(' AND OLD.%I IS NOT NULL',attname) ELSE '' END,' OR ' ORDER BY attnum)
            FILTER (WHERE append_only OR j->'fixed' ? attname::text),
        string_agg(format('NEW.%1$I IS DISTINCT FROM OLD.%1$I',attname) ||
            CASE WHEN j->'closing' ? attname::text THEN format(' AND (%s) IS NOT TRUE',j->'closing'->>attname::text) ELSE '' END,
            ' OR ' ORDER BY attnum) FILTER (WHERE NOT coalesce(j->'content' ? attname::text,false))
    INTO immutable,opening FROM pg_attribute WHERE attrelid=r.rel::regclass AND attnum>0 AND NOT attisdropped;

    IF j ? 'initial' THEN
        SELECT string_agg(CASE WHEN j ? 'original' THEN
                format('to_jsonb(NEW)->%1$L IS DISTINCT FROM coalesce(original->%1$L,''null''::jsonb)',a.attname)
            WHEN j->'closing' ? a.attname::text THEN format('(%s) IS NOT TRUE',j->'closing'->>a.attname::text)
            ELSE format('(NEW.%1$I IS NOT NULL AND NEW.%1$I IS DISTINCT FROM (%2$s))',a.attname,
                coalesce(pg_get_expr(d.adbin,d.adrelid),'NULL')) END,' OR ' ORDER BY a.attnum)
        INTO initial FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
        WHERE a.attrelid=r.rel::regclass AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated=''
            AND NOT (j->'initial' ? a.attname::text OR coalesce(j->'content' ? a.attname::text,false));
    END IF;
    EXECUTE format($ddl$
        CREATE OR REPLACE FUNCTION %1$s RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
        SET search_path=pg_catalog,public,pg_temp AS $guard$
        DECLARE t public.%2$I; original jsonb; must_open boolean := false;
        BEGIN
            IF TG_OP='UPDATE' THEN
                IF %3$s THEN RAISE insufficient_privilege; END IF;
                must_open := (%4$s);
            END IF;
            IF TG_OP<>'INSERT' THEN
                t := OLD;
                IF (%5$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
                IF TG_OP='DELETE' THEN
                    IF (%6$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
                    RETURN OLD;
                END IF;
                IF must_open AND (%7$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
            END IF;
            t := NEW;
            IF (%5$s) IS NOT TRUE OR (%8$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
            IF (%10$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
            IF TG_OP='INSERT' THEN
                IF (%9$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
                original := (%11$s);
                IF (%12$s) AND (%13$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
            END IF;
            IF must_open AND (%7$s) IS NOT TRUE THEN RAISE insufficient_privilege; END IF;
            RETURN NEW;
        END
        $guard$
    $ddl$,proc,r.rel,coalesce(immutable,'false'),coalesce(opening,'false'),write_rule,
        CASE WHEN append_only THEN 'false' ELSE coalesce(j->>'remove',open_rule) END,
        open_rule,coalesce(j->>'scope','true'),coalesce(j->>'add',open_rule),coalesce(j->>'check','true'),
        coalesce(j->>'original','NULL'),coalesce(initial,'false'),
        CASE WHEN j ? 'original' THEN 'false' ELSE open_rule END);
    EXECUTE 'REVOKE ALL ON FUNCTION '||proc||' FROM PUBLIC';
    EXECUTE format('CREATE OR REPLACE TRIGGER skadia_account_guard BEFORE INSERT OR UPDATE OR DELETE
        ON public.%I FOR EACH ROW WHEN (CURRENT_USER IN (%L,%L,%L)) EXECUTE FUNCTION %s',
        r.rel,skadia_db_role('skadia_account'),skadia_db_role('skadia_tool_rw'),skadia_db_role('skadia_tool_ro'),proc);
END
$fn$;

-- The grant checks use these existing roles to verify policy coverage.
CREATE VIEW legacy_roles AS
SELECT oid,rolname FROM pg_roles WHERE rolname IN (
    SELECT public.skadia_db_role('skadia_'||id) FROM unnest(ARRAY['request','readonly','sql_agent','push','stream','tiles']) id);

CREATE FUNCTION clear_policies(tab regclass) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE p record;
BEGIN
    FOR p IN SELECT polname FROM pg_policy WHERE polrelid=tab AND starts_with(polname,'sk_rule_') LOOP
        EXECUTE format('DROP POLICY %I ON %s',p.polname,tab);
    END LOOP;
END
$$;

-- Generated roles have no memberships. Only PUBLIC or a direct assignment
-- can add another permissive predicate to a generated role's command.
CREATE VIEW overlapping_policies AS
SELECT p.* FROM pg_policy p WHERE p.polpermissive AND starts_with(p.polname,'sk_rule_')
    AND EXISTS (SELECT FROM pg_policy q WHERE q.polrelid=p.polrelid AND q.polpermissive
        AND NOT starts_with(q.polname,'sk_rule_') AND (0=ANY(q.polroles) OR p.polroles && q.polroles)
        AND (p.polcmd='*' OR q.polcmd='*' OR p.polcmd=q.polcmd));

CREATE FUNCTION row_policy(tab regclass, label text, actors text, cmd text, clauses text) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE policy_name text := 'sk_rule_'||label;
BEGIN
    EXECUTE format('CREATE POLICY %I ON %s FOR %s TO %s %s',policy_name,tab,cmd,actors,clauses);
    IF EXISTS (SELECT FROM overlapping_policies WHERE polrelid=tab AND polname=policy_name) THEN
        EXECUTE format('CREATE POLICY %I ON %s AS RESTRICTIVE FOR %s TO %s %s',
            'sk_rule_limit_'||label,tab,cmd,actors,clauses);
    END IF;
END
$$;

CREATE FUNCTION account_rights(r skadia_rules.class) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE
    tab regclass := r.rel::regclass;
    accounts text := names('{account,tool_ro,tool_rw}');
    cond text; actor record; lim tool_limit; omitted name[]; rights text;
BEGIN
    IF r.kind='system' THEN RETURN; END IF;
    IF r.guarded THEN
        -- Limit the barrier to profiles. Series and spatial queries rely on predicate pushdown.
        EXECUTE format('CREATE OR REPLACE VIEW skadia_account.%I %s AS SELECT * FROM %s t WHERE %s WITH LOCAL CHECK OPTION',
            r.rel,CASE WHEN cardinality(r.directory)>0 THEN 'WITH (security_barrier=true)' ELSE '' END,tab,condition(r));
        IF r.kind='shared' THEN PERFORM install_guard(r); END IF;
        IF cardinality(r.directory)>0 THEN
            EXECUTE format('CREATE OR REPLACE VIEW public.skadia_accounts WITH (security_barrier=true) AS SELECT %s FROM %s',
                (SELECT string_agg(quote_ident(c),',') FROM unnest(r.directory) c),tab);
            EXECUTE 'REVOKE ALL ON public.skadia_accounts FROM PUBLIC,'||names();
            EXECUTE 'GRANT SELECT ON public.skadia_accounts TO '||accounts;
        END IF;
        tab := format('skadia_account.%I',r.rel)::regclass;
        EXECUTE format('REVOKE ALL ON %s FROM PUBLIC,%s',tab,names());
    ELSIF r.kind<>'catalog' THEN
        cond := condition(r);
        rights := format('WITH CHECK (%s)',concat_ws(' AND ',cond,links(r,r.rel,false)));
        IF r.kind='mixed' THEN
            -- Combine the two read paths before applying a restrictive copy.
            PERFORM row_policy(tab,'account',accounts,'SELECT',format('USING ((%s) OR %I IS NULL)',cond,r.col));
            PERFORM row_policy(tab,'account_insert',accounts,'INSERT',rights);
            PERFORM row_policy(tab,'account_update',accounts,'UPDATE',format('USING (%s) %s',cond,rights));
            PERFORM row_policy(tab,'account_delete',accounts,'DELETE',format('USING (%s)',cond));
        ELSE
            PERFORM row_policy(tab,'account',accounts,'ALL',format('USING (%s) %s',cond,rights));
        END IF;
    END IF;
    SELECT * INTO lim FROM tool_limit WHERE rel=r.rel;
    FOR actor IN SELECT * FROM identities WHERE NOT task AND id<>'unbound' LOOP
        CONTINUE WHEN actor.id<>'account' AND lim.deny_read;
        omitted := r.hidden || CASE WHEN actor.id<>'account' THEN lim.hidden END;
        rights := CASE WHEN cardinality(omitted)>0 THEN format('SELECT (%s)',columns_of(tab,omitted)) ELSE 'SELECT' END;
        IF actor.id<>'tool_ro' AND r.kind<>'catalog' AND r.predicates->>'write' IS DISTINCT FROM 'false' AND (actor.id='account' OR NOT coalesce(lim.deny_write,false)) THEN
            IF r.mutable THEN
                rights := rights || CASE WHEN cardinality(omitted)>0 THEN format(', INSERT (%s)',columns_of(tab,omitted)) ELSE ', INSERT' END || ', DELETE';
            END IF;
            rights := rights || CASE WHEN cardinality(omitted||r.fixed)>0 THEN format(', UPDATE (%s)',columns_of(tab,omitted||r.fixed)) ELSE ', UPDATE' END;
        END IF;
        EXECUTE format('GRANT %s ON %s TO %I',rights,tab,actor.dbrole);
    END LOOP;
END
$$;

-- SELECT FOR UPDATE requires UPDATE on a column. Reject actual writes
-- even when the underlying relation does not use row-level security.
CREATE FUNCTION reject_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE insufficient_privilege;
END
$$;

CREATE FUNCTION task_rights(r skadia_rules.class, secured boolean) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE
    tab regclass := r.rel::regclass;
    p record; lock_col name; lockers text;
BEGIN
    IF r.kind='series' THEN
        EXECUTE format('CREATE OR REPLACE VIEW skadia_task.%I AS SELECT * FROM %s',r.rel,tab);
        tab := format('skadia_task.%I',r.rel)::regclass;
        secured := false;
        EXECUTE format('REVOKE ALL ON %s FROM PUBLIC,%s',tab,names());
    END IF;
    FOR p IN SELECT *,skadia_db_role('sk_task_'||task) AS dbrole FROM purpose WHERE rel=r.rel LOOP
        EXECUTE format('GRANT %s ON %s TO %I',p.rights,tab,p.dbrole);
        IF secured THEN
            PERFORM row_policy(tab,p.task,quote_ident(p.dbrole),'ALL',
                format('USING (%1$s) WITH CHECK (%1$s)',coalesce(p.rows_only,'true')));
        ELSIF p.rows_only IS NOT NULL THEN
            RAISE EXCEPTION 'Register a table with row security for the restricted task on %.',r.rel;
        END IF;
        IF p.locks THEN
            SELECT a.attname INTO STRICT lock_col FROM pg_index i JOIN pg_attribute a
                ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0] WHERE i.indrelid=tab AND i.indisprimary;
            EXECUTE format('GRANT UPDATE (%I) ON %s TO %I',lock_col,tab,p.dbrole);
            lockers := concat_ws(',',lockers,quote_literal(p.dbrole));
        END IF;
    END LOOP;
    IF EXISTS (SELECT FROM pg_trigger WHERE tgrelid=tab AND tgname='skadia_lock_only') THEN
        EXECUTE format('DROP TRIGGER skadia_lock_only ON %s',tab);
    END IF;
    IF lockers IS NOT NULL THEN
        EXECUTE format('CREATE TRIGGER skadia_lock_only BEFORE UPDATE ON %s FOR EACH STATEMENT
            WHEN (CURRENT_USER IN (%s)) EXECUTE FUNCTION skadia_rules.reject_update()',tab,lockers);
    END IF;
END
$$;

-- Only an effective direct grant changes the state. Growing the time series does not.
CREATE VIEW partition_grants AS
SELECT DISTINCT p.rel,p.part FROM series_partitions p CROSS JOIN (
    SELECT rolname AS dbrole FROM pg_roles JOIN identities ON rolname=dbrole UNION ALL SELECT 'public'
) i
WHERE has_any_column_privilege(i.dbrole,p.part,'SELECT,INSERT,UPDATE,REFERENCES')
   OR has_table_privilege(i.dbrole,p.part,'DELETE,TRUNCATE,TRIGGER,MAINTAIN');

CREATE VIEW owned_sequences AS
SELECT d.refobjid AS parent,c.oid,c.relacl FROM pg_depend d JOIN application_relations c ON c.oid=d.objid AND c.relkind='S'
WHERE d.classid='pg_class'::regclass AND d.refclassid='pg_class'::regclass AND d.deptype IN ('a','i');

CREATE FUNCTION actual(r skadia_rules.class) RETURNS text LANGUAGE sql STABLE
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
    SELECT md5(string_agg(concat_ws('|',c.oid,c.relowner,c.relrowsecurity,c.relforcerowsecurity,c.relacl,c.reloptions,
        CASE WHEN c.relkind='v' THEN pg_get_viewdef(c.oid) END,
        CASE WHEN r.kind='series' THEN (SELECT string_agg(part::text,',' ORDER BY part)
             FROM partition_grants WHERE rel=r.rel) END,
        (SELECT string_agg(concat_ws(':',attname,attacl,atttypid,atttypmod),',' ORDER BY attnum)
            FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped),
        (SELECT string_agg(concat_ws(':',seq.oid,seq.relacl),',' ORDER BY seq.oid)
            FROM owned_sequences seq WHERE seq.parent=c.oid),
        (SELECT string_agg(concat_ws(':',polname,polcmd,polroles,polpermissive,pg_get_expr(polqual,polrelid),
            pg_get_expr(polwithcheck,polrelid)),',' ORDER BY polname) FROM pg_policy WHERE polrelid=c.oid),
        (SELECT string_agg(concat_ws(':',pg_get_triggerdef(t.oid),t.tgenabled,p.proowner,p.proacl,pg_get_functiondef(p.oid)),
            ',' ORDER BY tgname) FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid
            WHERE tgrelid=c.oid AND tgname IN ('skadia_account_guard','skadia_lock_only'))),';' ORDER BY c.oid))
    FROM application_relations c WHERE c.oid=r.rel::regclass OR
        (c.relnamespace IN ('skadia_account'::regnamespace,'skadia_task'::regnamespace) AND
         c.relname=r.rel) OR (cardinality(r.directory)>0 AND c.oid=to_regclass('public.skadia_accounts'))
$$;

CREATE FUNCTION wanted(r skadia_rules.class) RETURNS text LANGUAGE sql STABLE
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
    SELECT md5(concat_ws('|',current_database(),r,
        (SELECT l::text FROM tool_limit l WHERE l.rel=r.rel),
        (SELECT string_agg(p::text,',' ORDER BY task) FROM purpose p WHERE p.rel=r.rel),
        (SELECT string_agg(pg_get_constraintdef(oid),',' ORDER BY conname) FROM application_foreign_keys
            WHERE conrelid=r.rel::regclass)))
$$;

CREATE FUNCTION record_state(r skadia_rules.class) RETURNS void LANGUAGE sql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
    INSERT INTO applied VALUES (r.rel,wanted(r),actual(r))
        ON CONFLICT (rel) DO UPDATE SET wanted=excluded.wanted,actual=excluded.actual;
$$;

-- A procedure that commits between tables cannot set its own search path.
CREATE FUNCTION resolve_table(text) RETURNS regclass LANGUAGE sql STABLE
SET search_path=pg_catalog,public,pg_temp AS $$ SELECT to_regclass($1) $$;

CREATE FUNCTION withdraw(target text) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE tab regclass := resolve_table(target); obj regclass;
BEGIN
    IF tab IS NOT NULL THEN
        EXECUTE format('REVOKE ALL ON %s FROM %s',tab,names());
        PERFORM clear_policies(tab);
        FOR obj IN SELECT oid FROM owned_sequences WHERE parent=tab LOOP
            EXECUTE format('REVOKE ALL ON SEQUENCE %s FROM %s',obj,names());
        END LOOP;
    END IF;
    FOR obj IN SELECT oid FROM application_relations WHERE
        (relname=target AND relnamespace IN ('skadia_account'::regnamespace,'skadia_task'::regnamespace))
        OR (oid=to_regclass('public.skadia_accounts')
            AND EXISTS (SELECT FROM class WHERE rel=target AND cardinality(directory)>0)) LOOP
        EXECUTE format('REVOKE ALL ON %s FROM %s',obj,names());
    END LOOP;
    FOR obj IN SELECT part FROM partition_grants WHERE rel=target LOOP
        EXECUTE format('REVOKE ALL ON %s FROM PUBLIC,%s',obj,names());
    END LOOP;
END
$$;

CREATE FUNCTION apply_table(r skadia_rules.class) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE
    tab regclass := r.rel::regclass;
    secured boolean; obj regclass; writers text;
BEGIN
    PERFORM withdraw(r.rel);
    IF r.blocked THEN
        PERFORM record_state(r);
        RETURN;
    END IF;
    SELECT relrowsecurity INTO secured FROM pg_class WHERE oid=tab;
    IF (NOT r.guarded AND r.kind IN ('own','parent','mixed')) OR
        EXISTS (SELECT FROM purpose WHERE rel=r.rel AND rows_only IS NOT NULL) THEN
        IF NOT secured THEN
            EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY',tab);
            INSERT INTO previous VALUES(tab) ON CONFLICT DO NOTHING;
            secured := true;
        END IF;
    END IF;
    PERFORM account_rights(r);
    IF secured AND r.kind='catalog' THEN
        PERFORM row_policy(tab,'account',names(ARRAY(SELECT id FROM identities
            WHERE NOT task AND id<>'unbound' AND has_any_column_privilege(dbrole,tab,'SELECT'))),'SELECT','USING (true)');
    END IF;
    PERFORM task_rights(r,secured);
    FOR obj IN SELECT oid FROM owned_sequences WHERE parent=tab LOOP
        SELECT names(ARRAY(SELECT id FROM identities
        WHERE has_any_column_privilege(dbrole,tab,'INSERT') OR
            (r.guarded AND has_any_column_privilege(dbrole,format('skadia_account.%I',r.rel),'INSERT')) OR
            (r.kind='series' AND has_any_column_privilege(dbrole,format('skadia_task.%I',r.rel),'INSERT')))) INTO writers;
        IF writers IS NOT NULL THEN EXECUTE format('GRANT USAGE ON SEQUENCE %s TO %s',obj,writers); END IF;
    END LOOP;
    PERFORM record_state(r);
END
$$;

-- Only the administrator can change the storage of recordings.
CREATE FUNCTION skadia_task.compress_streams(enable boolean) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,public,pg_temp AS $$
BEGIN
    IF enable THEN
        ALTER TABLE activity_streams SET (timescaledb.compress,timescaledb.compress_segmentby='activity_id',
            timescaledb.compress_orderby='time DESC');
        PERFORM add_compression_policy('activity_streams', INTERVAL '7 days', if_not_exists=>true);
    ELSE
        PERFORM remove_compression_policy('activity_streams', if_exists=>true);
    END IF;
END
$$;
CREATE FUNCTION skadia_task.decompress_streams(part regclass) RETURNS void
LANGUAGE plpgsql STRICT SECURITY DEFINER SET search_path=pg_catalog,public,pg_temp AS $$
BEGIN
    IF part NOT IN (SELECT show_chunks('activity_streams')) THEN RAISE insufficient_privilege; END IF;
    PERFORM decompress_chunk(part,if_compressed=>true);
END
$$;
REVOKE ALL ON FUNCTION skadia_task.compress_streams(boolean),skadia_task.decompress_streams(regclass) FROM PUBLIC;
INSERT INTO routine VALUES ('skadia_task.compress_streams(boolean)','{admin}'),
    ('skadia_task.decompress_streams(regclass)','{admin}');

-- Auxiliary views and routine grants also have an installed state. A
-- second installer can leave them alone unless that state has changed.
CREATE FUNCTION auxiliary_state() RETURNS text LANGUAGE sql STABLE
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
    SELECT md5(string_agg(entry,E'\n' ORDER BY entry)) FROM (
        SELECT concat_ws('|',v.rel,v.readers,c.oid,c.relowner,c.relacl,c.reloptions,pg_get_viewdef(c.oid),
            (SELECT string_agg(a.attname||a.attacl::text,',' ORDER BY a.attnum) FROM pg_attribute a
                WHERE a.attrelid=c.oid AND a.attacl IS NOT NULL AND NOT a.attisdropped)) AS entry
        FROM existing_view v JOIN application_relations c ON c.relname=v.rel
            AND c.relnamespace IN ('public'::regnamespace,'skadia_account'::regnamespace)
        UNION ALL SELECT concat_ws('|',r.signature,r.callers,p.oid,p.proacl)
            FROM routine r JOIN pg_proc p ON p.oid=to_regprocedure(r.signature)
    ) objects
$$;

-- Rebind invoker views to the protected relations without changing the
-- existing clients' search path or profile guard.
CREATE FUNCTION extras() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE v record; target text; readers text; definition text;
BEGIN
    IF (SELECT auxiliary=auxiliary_state() FROM installation) THEN RETURN; END IF;
    FOR v IN SELECT * FROM routine WHERE to_regprocedure(signature) IS NOT NULL LOOP
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC,%s',v.signature::regprocedure,names());
        IF cardinality(v.callers)>0 THEN
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %s',v.signature::regprocedure,names(v.callers));
        END IF;
    END LOOP;
    FOR v IN SELECT * FROM existing_view LOOP
        target := format('public.%I',v.rel);
        IF to_regclass(target) IS NULL THEN
            target := format('skadia_account.%I',v.rel);
            IF to_regclass(target) IS NOT NULL THEN EXECUTE format('REVOKE ALL ON %s FROM %s',target,names()); END IF;
            CONTINUE;
        END IF;
        EXECUTE format('REVOKE ALL ON %s FROM %s',target,names());
        readers := names(v.readers);
        CONTINUE WHEN readers IS NULL;
        IF v.rel IN ('skadia_account_profile','skadia_activity_zone_profile','gear_cost_summary','skadia_activity_lift_labels') THEN
            -- Rebind the request identity checks as well as the relation names.
            definition := replace(replace(pg_get_viewdef(target::regclass),'skadia_account_profile_guard()',
                $q$NULLIF(current_setting('app.current_user_id',true),'')::uuid$q$),
                $q$CURRENT_USER = skadia_db_role('skadia_request'::text)$q$,
                format('CURRENT_USER IN (%s)',(SELECT string_agg(quote_literal(dbrole),',' ORDER BY id) FROM identities WHERE id=ANY(v.readers))));
            target := format('skadia_account.%I',v.rel);
            PERFORM set_config('search_path','pg_catalog,skadia_account,public,pg_temp',true);
            EXECUTE format('CREATE OR REPLACE VIEW %s WITH (security_invoker=true,security_barrier=true) AS %s',target,definition);
            PERFORM set_config('search_path','pg_catalog,public,skadia_rules,pg_temp',true);
            EXECUTE format('REVOKE ALL ON %s FROM PUBLIC,%s',target,names());
        END IF;
        EXECUTE format('GRANT SELECT ON %s TO %s',target,readers);
    END LOOP;
    UPDATE installation SET auxiliary=auxiliary_state();
END
$$;

-- Release only dependencies owned by the generator. PostgreSQL still
-- rejects the schema change if an unrelated object depends on it.
CREATE FUNCTION release(VARIADIC tables text[]) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE dependent oid[]; p record; views text;
BEGIN
    WITH RECURSIVE deps(obj) AS (
        SELECT rel::regclass::oid FROM unnest(tables) rel UNION
        SELECT w.ev_class FROM deps JOIN pg_depend d ON d.refclassid='pg_class'::regclass
            AND d.refobjid=deps.obj AND d.classid='pg_rewrite'::regclass
        JOIN pg_rewrite w ON w.oid=d.objid JOIN application_relations c ON c.oid=w.ev_class
        WHERE c.relnamespace IN ('skadia_account'::regnamespace,'skadia_task'::regnamespace) OR c.oid=to_regclass('public.skadia_accounts')
    ) SELECT array_agg(obj) INTO dependent FROM deps;
    INSERT INTO released SELECT rel FROM class WHERE to_regclass(rel)=ANY(dependent) ON CONFLICT DO NOTHING;
    INSERT INTO released SELECT c.rel FROM class c JOIN application_relations v ON v.relname=c.rel
        WHERE v.oid=ANY(dependent) ON CONFLICT DO NOTHING;
    FOR p IN SELECT DISTINCT polname,polrelid FROM pg_policy pol JOIN pg_depend d
        ON d.classid='pg_policy'::regclass AND d.objid=pol.oid AND d.refclassid='pg_class'::regclass
        WHERE starts_with(polname,'sk_rule_') AND (d.refobjid=ANY(dependent) OR polrelid=ANY(dependent))
          AND polrelid IN (SELECT oid FROM application_relations) LOOP
        EXECUTE format('DROP POLICY %I ON %s',p.polname,p.polrelid::regclass);
        INSERT INTO released VALUES (p.polrelid::regclass::text) ON CONFLICT DO NOTHING;
    END LOOP;
    SELECT string_agg(oid::regclass::text,',') INTO views FROM application_relations WHERE oid=ANY(dependent)
        AND (relnamespace IN ('skadia_account'::regnamespace,'skadia_task'::regnamespace) OR oid=to_regclass('public.skadia_accounts'));
    IF views IS NOT NULL THEN EXECUTE 'DROP VIEW '||views; END IF;
END
$$;

CREATE FUNCTION restore() RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
DECLARE r class;
BEGIN
    FOR r IN SELECT c.* FROM class c JOIN released USING(rel) WHERE to_regclass(c.rel) IS NOT NULL ORDER BY guarded DESC,rel LOOP
        PERFORM apply_table(r);
    END LOOP;
    PERFORM extras();
    DELETE FROM released;
END
$$;

-- Keep the installation incomplete across commits until every registered
-- relation has its expected rights, policies and views.
CREATE PROCEDURE apply_rules() LANGUAGE plpgsql AS $$
DECLARE work_rel text; tries int; pending text[]; stale text[];
BEGIN
    PERFORM skadia_rules.install_roles();
    pending := ARRAY(SELECT c.rel FROM skadia_rules.class c LEFT JOIN skadia_rules.applied a USING(rel)
        WHERE CASE WHEN skadia_rules.resolve_table(c.rel) IS NULL THEN false
            ELSE a.wanted IS DISTINCT FROM skadia_rules.wanted(c) OR a.actual IS DISTINCT FROM skadia_rules.actual(c)
              OR EXISTS (SELECT FROM skadia_rules.released x WHERE x.rel=c.rel) END
        ORDER BY c.guarded DESC,c.rel);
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

-- Map imports build relations and indexes in shared schemas.
CREATE FUNCTION map_ddl() RETURNS event_trigger LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $$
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
