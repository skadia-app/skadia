-- Interpret the register independently of the DDL generator. Include
-- negative grants, column grants, both paths to each view and lock rights.
CREATE TEMP VIEW task_targets AS
    SELECT i.id,i.dbrole,c.rel,c.kind,c.guarded,p.rights,p.locks,p.rows_only,
        CASE WHEN c.kind='series' THEN format('skadia_task.%I',c.rel)::regclass ELSE c.rel::regclass END tab
    FROM class c CROSS JOIN identities i LEFT JOIN purpose p ON p.task=i.id AND p.rel=c.rel
    WHERE i.task OR i.id='unbound';
CREATE TEMP TABLE rights AS
    SELECT t.*,permit[1] op, string_to_array(replace(permit[2],' ',''),',') columns
    FROM task_targets t CROSS JOIN LATERAL regexp_matches(regexp_replace(rights,'\s+',' ','g'),
        '(SELECT|UPDATE|INSERT|DELETE)(?: \(([^)]+)\))?', 'g') permit;
CREATE INDEX ON rights(dbrole,tab,op);
ANALYZE rights;
INSERT INTO expected SELECT id||'/'||rel FROM task_targets;
INSERT INTO expected SELECT id||'/'||signature FROM identities CROSS JOIN routine;
INSERT INTO expected SELECT id||'/'||rel FROM identities CROSS JOIN existing_view;

DO $$
DECLARE
    t record; bad text; permitted boolean; actor record; stmt text; target regclass; lock_col name;
BEGIN
    SELECT format('Missing restrictive copy of %s on %s',p.polname,p.polrelid::regclass) INTO bad
    FROM overlapping_policies p WHERE NOT EXISTS (
        SELECT FROM pg_policy q WHERE q.polrelid=p.polrelid AND NOT q.polpermissive
          AND q.polname='sk_rule_limit_'||substr(p.polname,length('sk_rule_')+1)
          AND q.polcmd=p.polcmd AND q.polroles=p.polroles
          AND pg_get_expr(q.polqual,q.polrelid) IS NOT DISTINCT FROM pg_get_expr(p.polqual,p.polrelid)
          AND pg_get_expr(q.polwithcheck,q.polrelid) IS NOT DISTINCT FROM pg_get_expr(p.polwithcheck,p.polrelid))
    LIMIT 1;
    IF bad IS NOT NULL THEN RAISE EXCEPTION '%',bad; END IF;
    SELECT format('Add a %s policy on %s for %s or revoke the grant.',op,c.relname,l.rolname) INTO bad
    FROM application_relations c CROSS JOIN legacy_roles l CROSS JOIN
        (VALUES ('SELECT','r'),('INSERT','a'),('UPDATE','w'),('DELETE','d')) cmd(op,code)
    WHERE c.relrowsecurity AND (EXISTS (SELECT FROM previous WHERE relation=c.oid)
        OR EXISTS (SELECT FROM pg_policy WHERE polrelid=c.oid AND starts_with(polname,'sk_rule_')))
        AND CASE WHEN op='DELETE' THEN has_table_privilege(l.oid,c.oid,op) ELSE has_any_column_privilege(l.oid,c.oid,op) END
        AND NOT EXISTS (SELECT FROM pg_policy p,unnest(p.polroles) role_id
            WHERE polrelid=c.oid AND polpermissive AND polcmd::text IN ('*',code)
              AND CASE WHEN role_id=0 THEN true ELSE pg_has_role(l.oid,role_id,'USAGE') END)
    LIMIT 1;
    IF bad IS NOT NULL THEN RAISE EXCEPTION '%',bad; END IF;
    FOR t IN SELECT * FROM task_targets LOOP
        SELECT attname INTO lock_col FROM pg_index i JOIN pg_attribute a
            ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0] WHERE i.indrelid=t.tab AND i.indisprimary AND t.locks;
        SELECT format('%s(%I)',operation,a.attname) INTO bad
        FROM pg_attribute a CROSS JOIN unnest(ARRAY['SELECT','UPDATE','INSERT','REFERENCES']) operation
        WHERE a.attrelid=t.tab AND a.attnum>0 AND NOT a.attisdropped
            AND has_column_privilege(t.dbrole,t.tab,a.attnum,operation) IS DISTINCT FROM
                ((operation='UPDATE' AND coalesce(a.attname=lock_col,false))
                 OR (operation='SELECT' AND t.rel='spatial_ref_sys')
                 OR EXISTS (SELECT FROM rights x WHERE x.dbrole=t.dbrole AND x.tab=t.tab AND x.op=operation
                    AND (x.columns IS NULL OR a.attname=ANY(x.columns)))) LIMIT 1;
        IF bad IS NOT NULL THEN RAISE EXCEPTION 'column privilege %.% %',t.id,t.rel,bad; END IF;
        IF has_table_privilege(t.dbrole,t.tab,'DELETE') IS DISTINCT FROM
            EXISTS (SELECT FROM rights x WHERE x.dbrole=t.dbrole AND x.tab=t.tab AND x.op='DELETE')
            OR has_table_privilege(t.dbrole,t.tab,'TRUNCATE,TRIGGER,MAINTAIN') THEN
            RAISE EXCEPTION 'table privilege %.%',t.id,t.rel;
        END IF;
        IF t.guarded AND has_any_column_privilege(t.dbrole,format('skadia_account.%I',t.rel),'SELECT,INSERT,UPDATE') OR
            t.kind='series' AND has_any_column_privilege(t.dbrole,t.rel,'SELECT,INSERT,UPDATE') THEN
            RAISE EXCEPTION 'unexpected relation %.%',t.id,t.rel;
        END IF;
        IF t.locks THEN
            PERFORM pg_temp.check_rows(t.dbrole,format('SELECT %I FROM %s LIMIT 0 FOR UPDATE',lock_col,t.tab),0);
            PERFORM pg_temp.check_rows(t.dbrole,format('UPDATE %s SET %2$I=%2$I WHERE false',t.tab,lock_col),-1);
        END IF;
        INSERT INTO result VALUES (t.id||'/'||t.rel);
    END LOOP;
    FOR t IN SELECT * FROM identities CROSS JOIN routine LOOP
        IF has_function_privilege(t.dbrole,t.signature,'EXECUTE')<>(t.id=ANY(t.callers)) THEN
            RAISE EXCEPTION 'routine privilege %.%',t.id,t.signature;
        END IF;
        INSERT INTO result VALUES (t.id||'/'||t.signature);
    END LOOP;
    FOR t IN SELECT * FROM identities CROSS JOIN existing_view LOOP
        target:=coalesce(to_regclass(format('skadia_account.%I',t.rel)),t.rel::regclass);
        IF has_table_privilege(t.dbrole,target,'SELECT')<>(t.id=ANY(t.readers)) OR
            (target<>t.rel::regclass AND has_any_column_privilege(t.dbrole,t.rel,'SELECT')) THEN
            RAISE EXCEPTION 'view privilege %.%',t.id,t.rel;
        END IF;
        INSERT INTO result VALUES (t.id||'/'||t.rel);
    END LOOP;
END
$$;

-- Check the effective account and tool rights, including future credentials.
DO $$
DECLARE t record; attr name; hidden boolean; writable boolean; readable boolean;
BEGIN
    FOR t IN SELECT c.*,i.dbrole,i.id,i.id<>'account' tool,coalesce(l.deny_read,false) deny_read,
        coalesce(l.insert_columns,'{}') inserts,coalesce(l.update_columns,'{}') updates,
        coalesce(l.may_delete,false) may_delete,coalesce(l.hidden,'{}') extra,
        CASE WHEN c.guarded THEN format('skadia_account.%I',c.rel)::regclass ELSE c.rel::regclass END tab
        FROM class c CROSS JOIN identities i LEFT JOIN tool_limit l ON c.rel=l.rel
        WHERE i.id IN ('account','tool_ro','tool_rw') LOOP
        writable:=t.predicates->>'write' IS DISTINCT FROM 'false' AND t.kind NOT IN ('system','catalog') AND t.id='account';
        readable:=t.kind<>'system' AND NOT (t.tool AND t.deny_read);
        -- The assistant's write role holds exactly the listed rights.
        IF has_table_privilege(t.dbrole,t.tab,'DELETE')<>(CASE WHEN t.id='tool_rw' THEN t.may_delete ELSE writable AND t.mutable END)
           OR has_table_privilege(t.dbrole,t.tab,'TRUNCATE,TRIGGER,MAINTAIN') THEN
            RAISE EXCEPTION 'table access %.%',t.id,t.rel;
        END IF;
        FOR attr IN SELECT attname FROM pg_attribute WHERE attrelid=t.tab AND attnum>0 AND NOT attisdropped LOOP
            hidden:=attr=ANY(t.hidden) OR (t.tool AND attr=ANY(t.extra));
            IF has_column_privilege(t.dbrole,t.tab,attr,'REFERENCES')
                OR has_column_privilege(t.dbrole,t.tab,attr,'SELECT')<>(readable AND NOT hidden)
                OR has_column_privilege(t.dbrole,t.tab,attr,'UPDATE')<>(CASE WHEN t.id='tool_rw' THEN attr=ANY(t.updates)
                    ELSE writable AND NOT hidden AND attr<>ALL(t.fixed) END)
                OR has_column_privilege(t.dbrole,t.tab,attr,'INSERT')<>(CASE WHEN t.id='tool_rw' THEN attr=ANY(t.inserts)
                    ELSE writable AND NOT hidden AND t.mutable END)
                OR (t.tool AND readable AND NOT hidden AND attr ~ '(token|secret|password_hash|^key_hash|ciphertext|_enc$|credential)') THEN
                RAISE EXCEPTION 'column access %.%.%',t.id,t.rel,attr;
            END IF;
        END LOOP;
    END LOOP;
END
$$;

-- Exercise both sides of each row predicate with rows the installer can
-- see. The identifier selects the sample, never the scope of the purpose.
SET LOCAL session_replication_role=replica;
DO $$
DECLARE
    t record; attrs jsonb; key_name text; key_value text; stmt text; hits int;
    actor name:=skadia_db_role('sk_task_maps');
BEGIN
    FOR t IN SELECT * FROM task_targets WHERE rows_only IS NOT NULL LOOP
        PERFORM pg_temp.prepare_table(t.tab);
        FOR idx IN 1..2 LOOP
            attrs:=jsonb_build_object('key',CASE WHEN idx=1 THEN 'geodata.' ELSE 'synthetic.' END||gen_random_uuid(),
                'task_key',CASE WHEN idx=1 THEN 'geodata.' ELSE 'synthetic.' END||gen_random_uuid(),
                'category',CASE WHEN idx=1 THEN 'geodata' ELSE 'other' END,
                'encrypted',(t.id='rekey')=(idx=1),
                'job_type',CASE WHEN idx=1 THEN 'photo_clip_embed' ELSE 'synthetic' END,
                'cache_key',CASE WHEN idx=1 THEN 'changepoints.synthetic' ELSE 'synthetic' END,
                'import_type',CASE WHEN idx=1 THEN 'document' ELSE 'other' END,
                'event_type',CASE WHEN idx=1 THEN 'gdpr_purge_started' ELSE 'login' END,
                'user_id',CASE WHEN idx<>1 OR t.rel<>'routing_profiles' THEN (SELECT id FROM subjects WHERE n=idx) END);
            key_name:=CASE WHEN t.rel IN ('server_settings','system_flags') THEN 'key'
                WHEN t.rel='auth_audit_log' OR t.id='ml' THEN 'user_id' ELSE 'id' END;
            key_value:=CASE WHEN key_name='id' THEN pg_temp.key_for(t.rel,idx)::text ELSE attrs->>key_name END;
            IF t.rel='agent_operations' THEN
                attrs:=attrs||jsonb_build_object('expires_at',statement_timestamp()+CASE WHEN idx=1 THEN interval '-1 day' ELSE interval '1 day' END);
                key_name:='audit_id';
                key_value:=pg_temp.reference_key('agent_audit_log',idx);
            END IF;
            stmt:=pg_temp.example(t.tab,idx,attrs);
            IF t.id='ml' AND t.rights LIKE '%INSERT%' THEN
                PERFORM pg_temp.check_rows(t.dbrole,CASE t.rel
                    WHEN 'analytics_cache' THEN format('INSERT INTO %s(user_id,cache_key,data) VALUES (%L,%L,''[]'')',t.tab,attrs->>'user_id',attrs->>'cache_key')
                    ELSE format('INSERT INTO %s(user_id,job_type) VALUES (%L,%L)',t.tab,attrs->>'user_id',attrs->>'job_type') END,
                    CASE WHEN idx=1 THEN 1 ELSE -1 END);
            ELSIF t.rights LIKE '%INSERT%' THEN
                PERFORM pg_temp.check_rows(t.dbrole,stmt,CASE WHEN idx=1 THEN 1 ELSE -1 END);
            END IF;
            EXECUTE stmt;
            PERFORM pg_temp.check_rows(t.dbrole,format('SELECT %1$I FROM %2$s WHERE %1$I=%3$L',key_name,t.tab,key_value),
                CASE WHEN idx=1 THEN 1 ELSE 0 END);
            IF t.rights LIKE '%DELETE%' THEN
                PERFORM pg_temp.check_rows(t.dbrole,format('DELETE FROM %s WHERE %I=%L',t.tab,key_name,key_value),
                    CASE WHEN idx=1 THEN 1 ELSE 0 END);
            END IF;
            EXECUTE format('DELETE FROM %s WHERE %I=%L',t.tab,key_name,key_value);
        END LOOP;
    END LOOP;
    SET LOCAL session_replication_role=origin;
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I',actor);
    PERFORM pg_temp.check_rows(actor,'CREATE FUNCTION public.synthetic_check() RETURNS int LANGUAGE sql AS ''SELECT 1''',-1);
END
$$;
