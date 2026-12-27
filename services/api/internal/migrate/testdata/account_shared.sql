-- A family describes the expected relationship to the fixture, independent
-- of the SQL expressions under test. Missing assignments fail the inventory.
CREATE TEMP TABLE family (rel text PRIMARY KEY, category text, example text, seed jsonb);
INSERT INTO family(rel,category) SELECT regexp_split_to_table(btrim(rels,E' \n'),'\s+'),category FROM (VALUES
    ('course','segments'),
    ('course_part','segment_versions course_version_controls checkpoint_course_projection
        segment_zone_confirmations segment_leaderboard_equivalence_groups segments_legacy_sub_type_hints
        segment_recalculation_segment_state segment_recalculation_runs segment_leaderboard_equivalence_group_versions
        target_course_eligibility_projection'),
    ('revision','segment_version_revisions'),
    ('object','target_places target_regions target_collections'),
    ('member','target_collection_members'),
    ('projection','target_object_search_projection target_collection_summary_projection'),
    ('summary','target_overlay_summary_projection'),
    ('note','target_user_content target_activity_observations'),
    ('report','target_reports'),
    ('status','target_report_status_events'),
    ('record','target_change_events target_revision_snapshots route_publication_events'),
    ('scope','governance_scopes governance_scope_target_bindings'),
    ('role','governance_actor_roles'),
    ('rights','governance_actor_target_projection'),
    ('access','object_access_scopes'),
    ('grant','object_access_grants'),
    ('snapshot','planned_route_snapshots route_profile_snapshots'),
    ('private','route_publication_privacy_reviews route_relationships'),
    ('publication','route_course_publications route_course_profile_projection'),
    ('relationship','route_course_relationships')
) f(category,rels);
CREATE TEMP TABLE states AS SELECT unnest(ARRAY['private','public','grant','withdrawn grant','withdrawn scope',
    'link','withdrawn link','valid','expired','future','revoked','draft','published','retired','deleted','owner only']) AS state;
CREATE TEMP TABLE viewers AS SELECT n,id,role_name FROM subjects JOIN (VALUES
    (1,'owner'),(2,'friend'),(3,'manager'),(4,'former'),(5,'other'),(6,'admin'),(7,'guest'),(8,'link')
) v(n,role_name) USING(n);
INSERT INTO expected SELECT concat_ws('/',rel,state,role_name) FROM class CROSS JOIN states CROSS JOIN viewers WHERE kind='shared';

SET LOCAL session_replication_role=replica;
DO $$
DECLARE
    r class; owner_id uuid := (SELECT id FROM subjects WHERE n=1); manager uuid := (SELECT id FROM subjects WHERE n=3);
    base jsonb; fixture text; k text;
BEGIN
    INSERT INTO users(id,username,registration_source,is_admin) SELECT id,id::text,'test',n=6 FROM subjects WHERE n<=6;
    PERFORM pg_temp.prepare_table('planned_routes');
    EXECUTE pg_temp.example('planned_routes',1);
    EXECUTE pg_temp.example('planned_routes',2,jsonb_build_object('user_id',owner_id));
    FOR r IN SELECT * FROM class WHERE kind='shared' ORDER BY rel LOOP
        EXECUTE format('DELETE FROM public.%I',r.rel);
        EXECUTE format('ALTER TABLE public.%I ADD COLUMN new_field int',r.rel);
        IF r.rel IN ('segment_versions','target_course_eligibility_projection','checkpoint_course_projection',
                'target_collection_members','segment_recalculation_runs') THEN
            EXECUTE format('ALTER TABLE public.%I ADD COLUMN visibility text',r.rel);
        END IF;
        PERFORM apply_table(r);
        PERFORM pg_temp.prepare_table(r.rel::regclass);
        base := jsonb_build_object('owner_user_id',owner_id,'created_by',owner_id,'added_by',owner_id,
            'author_user_id',owner_id,'actor_user_id',owner_id,'user_id',owner_id,'actor_type','user',
            'owner_kind','user','owner_scope','user','scope_id',pg_temp.key_for('governance_scopes',1),'visibility','private',
            'active_segment_version_id',pg_temp.key_for('segment_versions',1),
            'target_kind','place','object_kind','place','overlay_subject_kind','place',
            'subject_kind','published_course','publication_id',pg_temp.key_for('route_course_publications',1),
            'route_snapshot_id',pg_temp.key_for('planned_route_snapshots',1),
            'source_publication_id',pg_temp.key_for('route_course_publications',1),'target_publication_id',pg_temp.key_for('route_course_publications',2),
            'source_route_id',pg_temp.key_for('planned_routes',1),'target_route_id',pg_temp.key_for('planned_routes',2),
            'object_id',pg_temp.key_for('target_places',1),'target_id',pg_temp.key_for('target_places',1),
            'subject_id',pg_temp.key_for(CASE WHEN r.rel='route_course_profile_projection' THEN 'segments' ELSE 'target_places' END,1),
            'permissions','{edit_metadata}','permissions_scope','full','membership_visibility','public',
            'principal_kind','user','principal_user_id',(SELECT id FROM subjects WHERE n=2),
            'permission','view','publication_state','published','moderation_state','visible','resolver_effect','none',
            'member_kind','place','member_id',pg_temp.key_for('target_places',1));
        IF EXISTS (SELECT FROM pg_attribute WHERE attrelid=r.rel::regclass AND attname='owner_user_id') THEN
            base:=base||jsonb_build_object('created_by',(SELECT id FROM subjects WHERE n=5));
        END IF;
        IF r.rel='target_course_eligibility_projection' THEN base:=base||jsonb_build_object('target_kind','segment','target_id',pg_temp.key_for('segments',1)); END IF;
        IF r.rel IN ('governance_actor_roles','governance_actor_target_projection') THEN
            base:=base||jsonb_build_object('actor_user_id',manager);
        END IF;
        UPDATE family SET seed=base,example=pg_temp.example(r.rel::regclass,1,base) WHERE rel=r.rel;
        IF r.rel='governance_actor_target_projection' THEN
            FOREACH k IN ARRAY ARRAY['place','region','course','collection'] LOOP
                EXECUTE pg_temp.example(r.rel::regclass,1,base||jsonb_build_object('target_kind',k,
                    'target_id',pg_temp.key_for(CASE WHEN k='course' THEN 'segments' ELSE 'target_'||k||'s' END,1)));
            END LOOP;
        ELSE
            fixture := pg_temp.example(r.rel::regclass,1,base);
            EXECUTE fixture;
            IF r.rel='route_course_publications' THEN
                EXECUTE pg_temp.example(r.rel::regclass,2,base||jsonb_build_object('course_segment_id',pg_temp.key_for('segments',1),
                    'target_publication_id',NULL));
            END IF;
        END IF;
    END LOOP;
EXCEPTION WHEN OTHERS THEN RAISE EXCEPTION 'fixture for %: % (%)',r.rel,SQLERRM,SQLSTATE;
END
$$;

CREATE FUNCTION pg_temp.set_state(st text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    vis text := CASE WHEN st IN ('public','deleted','published','draft','retired','owner only') THEN 'public'
        WHEN st IN ('grant','withdrawn grant','withdrawn scope','link','withdrawn link') THEN 'shared' ELSE 'private' END;
    owner_id uuid := (SELECT id FROM subjects WHERE n=1);
    obj text; start_date timestamptz; end_date timestamptz;
BEGIN
    FOREACH obj IN ARRAY ARRAY['segments','target_places','target_regions','target_collections','target_user_content',
        'target_activity_observations','target_reports'] LOOP
        EXECUTE format('UPDATE %I SET visibility=$1,access_scope_id=$2',obj)
            USING vis,CASE WHEN vis='shared' THEN pg_temp.key_for('object_access_scopes',1) END;
    END LOOP;
    UPDATE target_collection_members SET membership_visibility=CASE WHEN st='owner only' THEN 'owner_only' ELSE 'public' END;
    UPDATE users SET deleted_at=CASE WHEN st='deleted' THEN now() END WHERE id=owner_id;
    UPDATE object_access_scopes SET revoked_at=CASE WHEN st='withdrawn scope' THEN now() END;
    UPDATE object_access_grants SET
        principal_kind=CASE WHEN st LIKE '%link' THEN 'link_token' ELSE 'user' END,
        principal_user_id=CASE WHEN st NOT LIKE '%link' THEN (SELECT id FROM subjects WHERE n=2) END,
        link_token_hash=CASE WHEN st LIKE '%link' THEN 'synthetic-link' END,
        revoked_at=CASE WHEN st NOT IN ('grant','link','withdrawn scope') THEN now() END;
    start_date := CASE WHEN st='future' THEN now()+interval '1 day' ELSE now()-interval '2 days' END;
    end_date := CASE WHEN st NOT IN ('valid','future') THEN now()-interval '1 day' END;
    UPDATE governance_actor_roles SET valid_from=start_date,valid_until=end_date,
        revoked_at=CASE WHEN st='revoked' THEN now() END;
    UPDATE governance_actor_target_projection SET valid_from=start_date,valid_until=end_date;
    UPDATE route_course_publications SET publication_state=CASE WHEN st='draft' THEN 'draft' ELSE 'published' END,
        retired_at=CASE WHEN st='retired' THEN now() END;
END
$$;

-- Recreate a derived row with edit permission alone. Check an existing
-- publication field and a previously unknown field independently.
DO $$
DECLARE
    actor name:=skadia_db_role('skadia_account'); editor uuid:=(SELECT id FROM subjects WHERE n=3);
    tab text; stmt text; seed jsonb; change jsonb; writable boolean;
BEGIN
    PERFORM pg_temp.set_state('valid');
    PERFORM set_config('app.current_user_id',editor::text,true);
    FOREACH tab IN ARRAY ARRAY['target_object_search_projection','target_collection_summary_projection',
        'segment_versions','target_course_eligibility_projection','checkpoint_course_projection',
        'target_collection_members','segment_recalculation_runs'] LOOP
        BEGIN
            change:=NULL;
            writable:=tab NOT IN ('target_collection_summary_projection','target_course_eligibility_projection');
            EXECUTE format('CREATE TEMP TABLE candidate AS SELECT x AS src FROM public.%I x',tab);
            EXECUTE format('GRANT SELECT ON candidate TO %I',actor);
            EXECUTE format('DELETE FROM public.%I',tab);
            stmt:=format('INSERT INTO %I SELECT (jsonb_populate_record(src,%%L)).* FROM pg_temp.candidate',tab);
            seed:=jsonb_build_object('visibility',NULL,'added_by',editor,'membership_visibility','inherit_collection','created_at',now(),
                'published_at',now(),'updated_at',now(),'status','queued','eligibility_visibility','private');
            IF tab='target_collection_members' THEN
                UPDATE governance_actor_target_projection SET permissions='{manage_members}' WHERE target_kind='collection';
            END IF;
            IF tab='target_object_search_projection' THEN
                SELECT to_jsonb(p)-'id' INTO seed FROM target_places p;
            END IF;
            PERFORM pg_temp.check_rows(actor,format(stmt,seed),CASE WHEN writable THEN 1 ELSE -1 END);
            FOREACH change IN ARRAY ARRAY['{"new_field":1}'::jsonb,'{"visibility":"public"}'::jsonb] LOOP
                PERFORM pg_temp.check_rows(actor,format(stmt,seed||change),CASE WHEN tab='target_collection_members' THEN 1 ELSE -1 END);
            END LOOP;
            IF tab='target_collection_members' THEN
                FOREACH change IN ARRAY ARRAY['{"membership_visibility":"owner_only"}'::jsonb,
                        '{"membership_visibility":"public_safe"}'::jsonb] LOOP
                    PERFORM pg_temp.check_rows(actor,format(stmt,seed||change),1);
                END LOOP;
                PERFORM pg_temp.check_rows(actor,format(stmt,seed||jsonb_build_object('added_by',gen_random_uuid())),-1);
            END IF;
            RAISE SQLSTATE 'P9002';
        EXCEPTION WHEN SQLSTATE 'P9002' THEN NULL;
            WHEN OTHERS THEN RAISE EXCEPTION 'insert % with %: %',tab,change,SQLERRM;
        END;
    END LOOP;
END
$$;

-- Change a real content column where one is registered. For link tables a
-- no-op still goes through both write predicates. new_field is unclassified.
CREATE FUNCTION pg_temp.check_shared(r class, family_name text, st text, viewer int)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    privileged boolean := viewer IN (1,6);
    manager boolean := viewer=3 AND st='valid';
    entitled boolean := (viewer=2 AND st='grant') OR (viewer=8 AND st='link');
    visible boolean := st IN ('public','published','draft','retired','deleted','owner only') OR entitled;
    published boolean := visible AND st NOT IN ('draft','retired');
    can_read boolean; can_write boolean; can_open boolean;
    actor name:=skadia_db_role('skadia_account');
    col name; assignment text; detach text := ''; n int; allow_delete boolean;
BEGIN
    can_write:=privileged OR manager;
    can_read:=can_write OR visible;
    can_open:=can_write;
    CASE family_name
        WHEN 'course','object','course_part','projection' THEN can_open:=privileged;
        WHEN 'member' THEN
            can_read:=can_write OR (visible AND st<>'owner only');
            can_open:=privileged;
        WHEN 'summary' THEN can_write:=false; can_open:=false;
        WHEN 'report' THEN can_open:=privileged;
        WHEN 'note' THEN can_read:=privileged OR visible; can_write:=privileged; can_open:=privileged;
        WHEN 'revision','status' THEN can_open:=false;
        WHEN 'record' THEN can_read:=viewer=1; can_write:=can_read; can_open:=false;
        WHEN 'scope' THEN can_read:=privileged OR manager; can_write:=privileged; can_open:=privileged;
        WHEN 'role' THEN can_read:=privileged OR viewer=3; can_write:=viewer=1; can_open:=can_write;
        WHEN 'rights' THEN can_read:=privileged OR viewer=3; can_write:=false; can_open:=false;
        WHEN 'access' THEN can_read:=privileged OR viewer=5 OR entitled; can_write:=privileged; can_open:=privileged;
        WHEN 'grant' THEN
            can_read:=privileged OR viewer=5 OR (viewer=2 AND st NOT LIKE '%link') OR (viewer=8 AND st LIKE '%link');
            can_write:=privileged; can_open:=privileged;
        WHEN 'snapshot' THEN can_read:=privileged OR manager OR published; can_write:=privileged; can_open:=privileged;
        WHEN 'private' THEN can_read:=privileged; can_write:=privileged; can_open:=privileged;
        WHEN 'publication','relationship' THEN
            can_read:=can_write OR published;
            can_open:=privileged;
    END CASE;
    IF r.rel IN ('target_collection_summary_projection','target_course_eligibility_projection') THEN
        can_write:=false; can_open:=false;
    END IF;
    n:=CASE WHEN family_name='rights' THEN 4 WHEN r.rel='route_course_publications' THEN 2 ELSE 1 END;
    PERFORM pg_temp.check_rows(actor,format('SELECT 1 FROM %I',r.rel),CASE WHEN can_read THEN n ELSE 0 END);
    col:=coalesce(r.predicates->'content'->>0,'new_field');
    assignment:=format('%1$I=%1$I',col);
    IF col='name' THEN assignment:=$q$name='Changed'$q$; END IF;
    IF manager AND family_name IN ('course_part','projection','relationship','publication') AND col<>'new_field' THEN
        SELECT string_agg(format('%I=%L',attname,CASE a.atttypid
            WHEN 'jsonb'::regtype THEN '{"changed":true}' WHEN 'text[]'::regtype THEN '{changed}'
            ELSE pg_temp.sample(r.rel::regclass,2,a) END),',') INTO STRICT assignment
        FROM pg_attribute a WHERE attrelid=r.rel::regclass AND r.predicates->'content' ? attname::text;
    END IF;
    -- A contribution cannot retain a withdrawn share. The author can
    -- always detach it and continue working on the private contribution.
    IF family_name IN ('note','report') AND starts_with(st,'withdrawn') THEN
        PERFORM pg_temp.check_rows(actor,format('UPDATE %I SET %s',r.rel,assignment),0);
        detach:=$q$, visibility='private', access_scope_id=NULL$q$;
    END IF;
    PERFORM pg_temp.check_rows(actor,format('UPDATE %I SET %s',r.rel,assignment||detach),n*can_write::int);
    PERFORM pg_temp.check_rows(actor,format('UPDATE %I SET new_field=1%s',r.rel,detach),n*can_open::int);
    allow_delete:=can_write AND NOT coalesce((r.predicates->>'append')::boolean,false)
        AND (can_open OR family_name IN ('member','course_part','projection','relationship'));
    PERFORM pg_temp.check_rows(actor,format('DELETE FROM %I',r.rel),n*allow_delete::int);
    IF NOT can_write THEN
        PERFORM pg_temp.check_rows(actor,(SELECT example FROM family WHERE rel=r.rel),-1);
    END IF;
END
$$;

DO $$
DECLARE st text; v record; c record; label text;
BEGIN
    FOR st IN SELECT state FROM states LOOP
        PERFORM pg_temp.set_state(st);
        FOR v IN SELECT * FROM viewers LOOP
            PERFORM set_config('app.current_user_id',CASE WHEN v.n>6 THEN '' ELSE v.id::text END,true);
            PERFORM set_config('app.admin',CASE WHEN v.n=6 THEN 'on' ELSE 'off' END,true);
            PERFORM set_config('app.link_token_hash',CASE WHEN v.n=8 THEN 'synthetic-link' ELSE '' END,true);
            FOR c IN SELECT r AS entry,category FROM class r JOIN family USING(rel) WHERE kind='shared' LOOP
                label:=concat_ws('/',(c.entry).rel,st,v.role_name);
                PERFORM pg_temp.check_shared(c.entry,c.category,st,v.n);
                INSERT INTO result VALUES (label);
            END LOOP;
        END LOOP;
    END LOOP;
EXCEPTION WHEN OTHERS THEN RAISE EXCEPTION 'state %: % (%)',label,SQLERRM,SQLSTATE;
END
$$;

-- The former manager has a scope of their own. Even a current publisher
-- cannot attach that scope to the original or to one of its copies.
DO $$
DECLARE
    r record; actor name:=skadia_db_role('skadia_account');
    former uuid := (SELECT id FROM subjects WHERE n=4);
    other_scope uuid := pg_temp.key_for('object_access_scopes',4);
    own_scope uuid := pg_temp.key_for('object_access_scopes',1);
    owner_id uuid := (SELECT id FROM subjects WHERE n=1);
    friend uuid := (SELECT id FROM subjects WHERE n=2);
    stmt text;
BEGIN
    PERFORM pg_temp.set_state('private');
    PERFORM set_config('app.admin','off',true),set_config('app.link_token_hash','',true);
    INSERT INTO object_access_scopes(id,owner_kind,owner_user_id,scope_kind)
        VALUES(other_scope,'user',former,'manual');
    INSERT INTO object_access_grants(access_scope_id,principal_kind,principal_user_id,permission)
        VALUES(other_scope,'user',former,'view');
    UPDATE governance_actor_target_projection SET actor_user_id=former,permissions='{publish}',valid_until=NULL;
    FOR r IN SELECT c.rel,a.attname FROM class c JOIN pg_attribute a ON a.attrelid=c.rel::regclass
        WHERE c.predicates ? 'scope' AND a.attname IN ('access_scope_id','access_scope_id_snapshot')
        AND NOT a.attisdropped LOOP
        PERFORM set_config('app.current_user_id',owner_id::text,true);
        stmt:=format('UPDATE %I SET %I=%L',r.rel,r.attname,other_scope);
        PERFORM pg_temp.check_rows(actor,stmt,-1);
        PERFORM set_config('app.current_user_id',former::text,true);
        PERFORM pg_temp.check_rows(actor,stmt,0);
    END LOOP;
    UPDATE governance_actor_target_projection SET valid_until=now()-interval '1 minute';
    PERFORM pg_temp.check_rows(actor,'SELECT 1 FROM target_collections',0);

    PERFORM set_config('app.current_user_id',owner_id::text,true);
    -- Each relationship needs both parents for writes. With only one
    -- parent the actor still sees the link but cannot edit it.
    FOR idx IN 1..2 LOOP
        BEGIN
            DELETE FROM planned_routes WHERE id=pg_temp.key_for('planned_routes',idx);
            DELETE FROM route_course_publications WHERE id=pg_temp.key_for('route_course_publications',idx);
            PERFORM pg_temp.check_rows(actor,'UPDATE route_relationships SET new_field=1',-1);
            PERFORM pg_temp.check_rows(actor,'UPDATE route_course_relationships SET metadata=metadata',-1);
            RAISE SQLSTATE 'P9002';
        EXCEPTION WHEN SQLSTATE 'P9002' THEN NULL;
        END;
    END LOOP;
    PERFORM pg_temp.check_rows(actor,'UPDATE segments SET effort_count=3',-1);
    PERFORM pg_temp.check_rows(actor,'UPDATE segments SET athlete_count=2',-1);
    PERFORM pg_temp.check_rows(actor,'UPDATE segments SET source_activity_id=gen_random_uuid()',-1);
    PERFORM pg_temp.check_rows(actor,'UPDATE target_collection_members SET member_id=gen_random_uuid()',-1);
    PERFORM pg_temp.check_rows(actor,'UPDATE target_collection_members SET member_kind=''course''',-1);
    PERFORM pg_temp.check_rows(actor,format('INSERT INTO target_report_status_events(report_id,actor_user_id,status)
        SELECT id,%L,''resolved'' FROM target_reports',friend),-1);
    PERFORM pg_temp.check_rows(actor,format('INSERT INTO target_report_status_events(report_id,actor_user_id,status)
        SELECT id,%L,''resolved'' FROM target_reports',owner_id),1);
    -- The writer of a contribution can use the owner's scope only while
    -- their own grant from that owner is in force.
    PERFORM set_config('app.current_user_id',friend::text,true);
    FOR r IN SELECT rel,CASE WHEN category='note' THEN 'user_id' ELSE 'author_user_id' END author
        FROM family WHERE category IN ('note','report') LOOP
        EXECUTE format('UPDATE public.%I SET %I=$1',r.rel,r.author) USING friend;
        stmt:=format('UPDATE %I SET access_scope_id=%L',r.rel,own_scope);
        PERFORM pg_temp.check_rows(actor,stmt,-1);
        UPDATE object_access_grants SET revoked_at=NULL WHERE access_scope_id=own_scope;
        PERFORM pg_temp.check_rows(actor,stmt,1);
        UPDATE object_access_grants SET revoked_at=now() WHERE access_scope_id=own_scope;
        PERFORM pg_temp.check_rows(actor,stmt,-1);
    END LOOP;
END
$$;

-- Exercise each supported kind with a distinct subject key. The regular
-- state matrix uses the first subject so that each count is independent.
DO $$
DECLARE
    actor name:=skadia_db_role('skadia_account'); k record; r record; kind_count int;
    manager uuid:=(SELECT id FROM subjects WHERE n=3);
    author uuid:=(SELECT id FROM subjects WHERE n=2);
    moderate text:='UPDATE target_reports SET moderation_state=''hidden'',resolver_effect=''changed''';
BEGIN
    PERFORM set_config('app.current_user_id',(SELECT id::text FROM subjects WHERE n=1),true);
    UPDATE target_user_content SET user_id=(SELECT id FROM subjects WHERE n=1);
    UPDATE target_activity_observations SET user_id=(SELECT id FROM subjects WHERE n=1);
    FOR r IN SELECT f.*,a.attname FROM family f JOIN pg_attribute a ON a.attrelid=f.rel::regclass
        WHERE a.attname IN ('overlay_subject_kind','object_kind','target_kind','member_kind')
            AND f.rel<>'target_course_eligibility_projection' AND NOT a.attisdropped LOOP
        kind_count:=CASE r.attname WHEN 'object_kind' THEN 2 WHEN 'overlay_subject_kind' THEN 5 WHEN 'member_kind' THEN 8 ELSE 7 END;
        FOR k IN SELECT idx,kind,pg_temp.key_for(src,1) id FROM (VALUES
            (2,'region','target_regions'),(3,'collection','target_collections'),(4,'course','segments'),
            (5,'route_publication','route_course_publications'),(6,'privacy_zone','user_privacy_zones'),
            (7,'tag_zone','tag_zones'),(8,'external_ref',NULL)) kinds(idx,kind,src)
            WHERE idx<=kind_count AND NOT (r.rel='governance_actor_target_projection' AND idx<=4) LOOP
            EXECUTE pg_temp.example(r.rel::regclass,k.idx,r.seed||jsonb_build_object(r.attname,k.kind,
                CASE r.attname WHEN 'overlay_subject_kind' THEN 'subject_id' ELSE replace(r.attname,'_kind','_id') END,
                CASE WHEN k.kind<>'external_ref' THEN k.id END,'member_ref','sample','collection_id',pg_temp.key_for('target_collections',1)));
        END LOOP;
        PERFORM pg_temp.check_rows(actor,format('SELECT DISTINCT %I FROM %I',r.attname,r.rel),kind_count);
    END LOOP;
    PERFORM pg_temp.set_state('valid');
    UPDATE target_reports SET author_user_id=author;
    PERFORM pg_temp.check_rows(actor,moderate,5);
    PERFORM set_config('app.current_user_id',(SELECT id::text FROM subjects WHERE n=6),true),set_config('app.admin','on',true);
    PERFORM pg_temp.check_rows(actor,moderate,5);
    PERFORM set_config('app.current_user_id',manager::text,true),set_config('app.admin','off',true);
    UPDATE governance_actor_target_projection SET actor_user_id=manager,permissions='{edit_metadata}';
    PERFORM pg_temp.check_rows(actor,moderate,-1);
    UPDATE governance_actor_target_projection SET permissions='{manage_reports}';
    PERFORM pg_temp.check_rows(actor,moderate,5);
    PERFORM set_config('app.current_user_id',author::text,true);
    PERFORM pg_temp.check_rows(actor,'UPDATE target_reports SET moderation_state=''redacted''',5);
    PERFORM pg_temp.check_rows(actor,'UPDATE target_reports SET moderation_state=''redacted'',resolver_effect=''changed''',-1);
    PERFORM pg_temp.check_rows(actor,'UPDATE target_reports SET moderation_state=''hidden''',-1);
    UPDATE target_reports SET moderation_state='redacted';
    PERFORM pg_temp.check_rows(actor,'UPDATE target_reports SET moderation_state=''visible''',-1);
END
$$;
