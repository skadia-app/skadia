INSERT INTO expected SELECT rel FROM class WHERE kind<>'shared';
-- Retain all application triggers, constraints and foreign keys for these writes.
CREATE FUNCTION pg_temp.assert_owner(key uuid) RETURNS boolean LANGUAGE plpgsql COST 0.0001 AS $$
BEGIN
    IF key<>current_setting('app.current_user_id')::uuid THEN RAISE EXCEPTION 'unexpected profile'; END IF;
    RETURN true;
END
$$;
DO $$
DECLARE
    actor name:=skadia_db_role('skadia_account'); a record; v record; session_id uuid; id_list text; version_sql text;
BEGIN
    INSERT INTO users(id,username,registration_source) SELECT id,id::text,'test' FROM subjects WHERE n<=2;
    SELECT string_agg(quote_literal(id),',') INTO id_list FROM subjects WHERE n<=2;
    PERFORM pg_temp.check_rows(skadia_db_role('skadia_request'),'SELECT * FROM skadia_accounts WHERE id IN ('||id_list||')',2);
    PERFORM pg_temp.check_rows(skadia_db_role('skadia_request'),'DELETE FROM skadia_accounts WHERE false',-1);
    FOR a IN SELECT id FROM subjects WHERE n<=2 LOOP
        PERFORM set_config('app.current_user_id',a.id::text,true);
        PERFORM pg_temp.check_rows(actor,'SELECT * FROM skadia_accounts WHERE id IN ('||id_list||')',2);
        PERFORM pg_temp.check_rows(actor,'SELECT username FROM users WHERE pg_temp.assert_owner(id)',1);
        EXECUTE format('SET LOCAL ROLE %I',actor);
        SET LOCAL search_path=skadia_account,public,pg_temp;
        UPDATE users SET display_name='Example';
        IF NOT FOUND THEN RAISE EXCEPTION 'expected a writable profile'; END IF;
        INSERT INTO chat_sessions(user_id,title) VALUES(a.id,'Example') RETURNING id INTO session_id;
        INSERT INTO chat_messages(session_id,role,content) VALUES(session_id,'user','Example');
        INSERT INTO routing_profiles(user_id,name,base_profile,config,predicates)
            VALUES(a.id,'Example','trekking','{}','[{"sport":"cycling","sub_type":"mountain"}]');
        INSERT INTO health_snapshots(user_id,source_type,measured_at_utc) VALUES(a.id,'manual',now());
        INSERT INTO segments(created_by,name,visibility) VALUES(a.id,'Example','private');
        INSERT INTO activities(user_id,sport_type,started_at) VALUES(a.id,'running',now());
        RESET ROLE;
        SET LOCAL search_path=public,skadia_rules,pg_temp;
    END LOOP;
    -- An editor can add a private version. The default visibility requires publication rights.
    FOR a IN SELECT s.id,o.id editor,x.id segment FROM subjects s JOIN subjects o ON o.n=3-s.n
        JOIN segments x ON x.created_by=s.id LOOP
        WITH scope AS (INSERT INTO governance_scopes(kind,owner_scope,owner_user_id,origin_key)
            VALUES('user_space','user',a.id,'test') RETURNING id)
        INSERT INTO governance_actor_target_projection(actor_type,actor_user_id,scope_id,target_kind,target_id,permissions,permissions_scope)
            SELECT 'user',a.editor,id,'course',a.segment,'{edit_metadata}','full' FROM scope;
        version_sql:=format($q$INSERT INTO segment_versions(segment_id,version_number,track,valid_from,eligibility_visibility)
            VALUES(%L,%%s,ST_GeomFromText('LINESTRING(1 1,1.01 1.01)',4326),CURRENT_DATE,%%s)$q$,a.segment);
        PERFORM set_config('app.current_user_id',a.editor::text,true);
        PERFORM pg_temp.check_rows(actor,format(version_sql,1,quote_literal('private')),1);
        PERFORM pg_temp.check_rows(actor,format(version_sql,1,quote_literal('public')),-1);
        EXECUTE format(version_sql,1,quote_literal('private'));
        PERFORM pg_temp.check_rows(actor,format(version_sql,2,'DEFAULT'),-1);
        PERFORM set_config('app.current_user_id',a.id::text,true);
        PERFORM pg_temp.check_rows(actor,format(version_sql,2,'DEFAULT'),1);
    END LOOP;
    FOR a IN SELECT s.id,o.id other_id,x.id activity FROM subjects s JOIN subjects o ON o.n=3-s.n JOIN activities x ON x.user_id=o.id LOOP
        PERFORM set_config('app.current_user_id',a.id::text,true);
        PERFORM pg_temp.check_rows(actor,format('SELECT 1 FROM activities WHERE user_id=%L',a.other_id),0);
        FOR v IN SELECT * FROM existing_view LOOP
            PERFORM pg_temp.check_rows(actor,format('SELECT * FROM %I x WHERE to_jsonb(x)::text ~ %L',v.rel,a.other_id||'|'||a.activity),
                CASE WHEN 'account'=ANY(v.readers) THEN 0 ELSE -1 END);
        END LOOP;
        PERFORM pg_temp.check_rows(actor,'SELECT * FROM skadia_account_profile',1);
    END LOOP;
    RAISE SQLSTATE 'P9002';
EXCEPTION WHEN SQLSTATE 'P9002' THEN NULL;
END
$$;
SET LOCAL session_replication_role=replica;
DO $$
DECLARE
    r class; n int; stmt text; who uuid;
BEGIN
    FOR r IN SELECT * FROM class WHERE kind IN ('own','parent','mixed','series') ORDER BY rel LOOP
        IF r.kind<>'series' THEN PERFORM pg_temp.prepare_table(r.rel::regclass); END IF;
        FOR idx IN 1..2 LOOP
            SELECT id INTO who FROM subjects WHERE subjects.n=idx;
            stmt := pg_temp.example(r.rel::regclass,idx);
            IF r.rel='segment_efforts' THEN
                stmt := format('INSERT INTO segment_efforts(id,segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s,match_source_id,match_identity_key,leaderboard_equivalence_group_id)
                    VALUES(%L,%L,%L,%L,%L,%L,180,%L,%L,%L)',pg_temp.key_for(r.rel,idx),pg_temp.key_for('segments',idx),
                    pg_temp.key_for('segment_versions',idx),pg_temp.key_for('activities',idx),who,date '2038-01-01'+idx,
                    gen_random_uuid(),gen_random_uuid(),pg_temp.key_for('segment_leaderboard_equivalence_groups',idx));
            END IF;
            EXECUTE stmt;
        END LOOP;
    END LOOP;
EXCEPTION WHEN OTHERS THEN RAISE EXCEPTION 'fixture for %: % (%)',r.rel,SQLERRM,SQLSTATE;
END
$$;
DO $$
DECLARE
    r class; n int; who uuid; other_id uuid; supplied text; stmt text;
    actor name:=skadia_db_role('skadia_account'); read_col name; write_col name;
    found_rows int; expected_rows int; f record;
BEGIN
    FOR r IN SELECT * FROM class WHERE kind<>'shared' ORDER BY rel LOOP
        SELECT attname INTO STRICT read_col FROM pg_attribute WHERE attrelid=r.rel::regclass AND attnum>0
            AND NOT attisdropped AND attname<>ALL(r.hidden) ORDER BY attnum LIMIT 1;
        IF r.kind IN ('system','catalog') THEN
            IF r.kind='system' THEN
                PERFORM pg_temp.check_rows(actor,format('SELECT %I FROM %s',read_col,r.rel),-1);
            ELSIF (SELECT relrowsecurity FROM pg_class WHERE oid=r.rel::regclass) THEN
                PERFORM pg_temp.prepare_table(r.rel::regclass);
                EXECUTE pg_temp.example(r.rel::regclass,1);
                FOR f IN SELECT * FROM identities WHERE id IN ('account','tool_ro','tool_rw') LOOP
                    PERFORM pg_temp.check_rows(f.dbrole,format('SELECT %I FROM %s LIMIT 1',read_col,r.rel),
                        CASE WHEN f.id<>'account' AND EXISTS (SELECT FROM tool_limit WHERE rel=r.rel AND deny_read)
                            THEN -1 ELSE 1 END);
                END LOOP;
            ELSE
                PERFORM pg_temp.check_rows(actor,format('SELECT %I FROM %s LIMIT 0',read_col,r.rel),0);
                IF NOT has_column_privilege(actor,r.rel,read_col,'SELECT') THEN RAISE EXCEPTION 'catalog %',r.rel; END IF;
            END IF;
            PERFORM pg_temp.check_rows(actor,format('DELETE FROM %s WHERE false',r.rel),-1);
            PERFORM pg_temp.check_rows(actor,format('UPDATE %s SET %I=DEFAULT WHERE false',r.rel,read_col),-1);
            PERFORM pg_temp.check_rows(actor,format('INSERT INTO %s DEFAULT VALUES',r.rel),-1);
        ELSE
            SELECT attname INTO STRICT write_col FROM pg_attribute WHERE attrelid=r.rel::regclass AND attnum>0
                AND NOT attisdropped AND attgenerated='' AND attidentity='' AND attname<>ALL(r.fixed) ORDER BY attnum LIMIT 1;
            FOR idx IN 1..2 LOOP
                SELECT id INTO who FROM subjects WHERE subjects.n=idx;
                other_id:=pg_temp.key_for(r.parent,3-idx);
                PERFORM set_config('app.current_user_id',who::text,true);
                expected_rows:=1;
                IF r.kind='mixed' THEN EXECUTE format('SELECT count(*)+1 FROM %I WHERE %I IS NULL',r.rel,r.col) INTO expected_rows; END IF;
                PERFORM pg_temp.check_rows(actor,format('SELECT %I FROM %I',r.col,r.rel),expected_rows);
                PERFORM pg_temp.check_rows(actor,format('SELECT %I FROM %I WHERE %I=%L',r.col,r.rel,r.col,pg_temp.key_for(r.parent,idx)),1);
                PERFORM pg_temp.check_rows(actor,format('UPDATE %I SET %2$I=%2$I',r.rel,write_col),1);
                PERFORM pg_temp.check_rows(actor,format('DELETE FROM %I',r.rel),CASE WHEN r.mutable THEN 1 ELSE -1 END);
                supplied := pg_temp.example(r.rel::regclass,5-idx,jsonb_build_object(r.col,other_id));
                IF r.rel='segment_efforts' THEN
                    supplied := format('INSERT INTO segment_efforts(segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s,match_source_id,match_identity_key,leaderboard_equivalence_group_id)
                        VALUES(%L,%L,%L,%L,now(),180,gen_random_uuid(),gen_random_uuid(),%L)',
                        pg_temp.key_for('segments',3-idx),pg_temp.key_for('segment_versions',3-idx),
                        pg_temp.key_for('activities',3-idx),other_id,pg_temp.key_for('segment_leaderboard_equivalence_groups',3-idx));
                END IF;
                PERFORM pg_temp.check_rows(actor,supplied,-1);
                PERFORM pg_temp.check_rows(actor,format('UPDATE %I SET %I=%L',r.rel,r.col,other_id),-1);
                FOREACH read_col IN ARRAY r.fixed LOOP
                    PERFORM pg_temp.check_rows(actor,format('UPDATE %I SET %2$I=%2$I',r.rel,read_col),-1);
                END LOOP;
                IF r.guarded THEN
                    PERFORM pg_temp.check_rows(actor,format('SELECT 1 FROM public.%I',r.rel),-1);
                END IF;
            END LOOP;
        END IF;
        INSERT INTO result VALUES (r.rel);
    END LOOP;
END
$$;

-- References other than the main account link are independently writable
-- columns. Check the own target, a target of the other account, a missing
-- target and no target, for a changed and for a new row. A new row replaces the
-- one of the fixture, so a table that refers to itself is checked only changed.
DO $$
DECLARE
    f record; actor name:=skadia_db_role('skadia_account');
    a uuid := (SELECT id FROM subjects WHERE n=1);
    stmt text; target text; expected_rows int;
BEGIN
    PERFORM set_config('app.current_user_id',a::text,true);
    FOR f IN SELECT c.rel,a1.attname,p.rel parent,NOT a1.attnotnull AS optional,c.mutable AND c.kind<>'series' AND p.rel<>c.rel AS creates FROM pg_constraint k
        JOIN class c ON c.rel::regclass=k.conrelid AND c.kind IN ('own','parent','mixed','series')
        JOIN class p ON p.rel::regclass=k.confrelid AND p.kind IN ('own','parent','mixed','series') AND p.rel<>'users'
        JOIN pg_attribute a1 ON a1.attrelid=k.conrelid AND a1.attnum=k.conkey[1]
        WHERE k.contype='f' AND cardinality(k.conkey)=1 AND a1.attname<>c.col
        UNION SELECT rel,'activity_id','activities',false,false FROM class WHERE rel='segment_efforts' LOOP
        stmt:=format('UPDATE %I SET %I=',f.rel,f.attname);
        PERFORM pg_temp.check_rows(actor,stmt||quote_literal(pg_temp.reference_key(f.parent,1)),1);
        PERFORM pg_temp.check_rows(actor,stmt||quote_literal(pg_temp.reference_key(f.parent,2)),-1);
        PERFORM pg_temp.check_rows(actor,stmt||quote_literal(pg_temp.reference_key(f.parent,3)),-1);
        IF f.optional THEN PERFORM pg_temp.check_rows(actor,stmt||'NULL',1); END IF;
        CONTINUE WHEN NOT f.creates;
        FOR target,expected_rows IN SELECT pg_temp.reference_key(f.parent,1),1 UNION ALL SELECT pg_temp.reference_key(f.parent,2),-1
            UNION ALL SELECT pg_temp.reference_key(f.parent,3),-1 UNION ALL SELECT NULL,1 WHERE f.optional LOOP
            PERFORM pg_temp.check_rows(actor,format('DELETE FROM %I; ',f.rel)||
                pg_temp.example(f.rel::regclass,1,jsonb_build_object(f.attname,target)),expected_rows);
        END LOOP;
    END LOOP;
END
$$;

DO $$
DECLARE
    r class; actor name; names name[]; sid uuid := (SELECT id FROM subjects WHERE n=2);
BEGIN
    SELECT * INTO STRICT r FROM class WHERE cardinality(directory)>0;
    SELECT array_agg(attname ORDER BY attnum) INTO names FROM pg_attribute
        WHERE attrelid='public.skadia_accounts'::regclass AND attnum>0 AND NOT attisdropped;
    IF names IS DISTINCT FROM r.directory OR names<>'{id,username,display_name,is_active,deleted_at}' THEN
        RAISE EXCEPTION 'directory fields: %',names;
    END IF;
    FOR actor IN SELECT dbrole FROM identities WHERE id IN ('account','tool_ro','tool_rw') LOOP
        PERFORM pg_temp.check_rows(actor,format('SELECT * FROM skadia_accounts WHERE id=%L',sid),1);
        PERFORM pg_temp.check_rows(actor,format('SELECT * FROM users WHERE id=%L',sid),
            CASE WHEN actor=skadia_db_role('skadia_account') THEN 0 ELSE -1 END);
        PERFORM pg_temp.check_rows(actor,'DELETE FROM skadia_accounts WHERE false',-1);
        PERFORM pg_temp.check_rows(actor,'SELECT password_hash FROM public.users',-1);
    END LOOP;
END
$$;
