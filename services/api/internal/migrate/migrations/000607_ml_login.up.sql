-- A purpose and a login of its own for the ML service. The service works for
-- all accounts and never assumes a role, so its login inherits this purpose.

-- What the service reads and writes, column by column. Its test suite
-- compares this list with the columns the database reports as used.
INSERT INTO skadia_rules.purpose(task,rel,rights,rows_only,locks) VALUES
    ('ml','activities','SELECT (id,user_id,sport_type,started_at,ended_at,elapsed_time_s,elevation_gain_m,avg_heart_rate,avg_power_w,source,parent_id,is_virtual,exclude_from_heatmap,is_group_secondary,exclude_from_totals,exclude_from_load,exclude_from_records,exclude_from_segments,exclude_from_places,exclude_from_gear)',NULL,false),
    ('ml','activity_fusion_memberships','SELECT (merged_id,source_id,user_id)',NULL,false),
    ('ml','activity_photos','SELECT (id,user_id,content_type,created_at,clip_embedding,file_id,clip_embedding_error,clip_embedding_error_file_id,clip_embedding_error_file_updated_at), UPDATE (clip_embedding,clip_embedding_error,clip_embedding_error_file_id,clip_embedding_error_file_updated_at)',NULL,false),
    ('ml','activity_rr_intervals','SELECT (activity_id,seq,rr_ms)',NULL,false),
    ('ml','activity_streams','SELECT (time,activity_id,altitude_m,speed_ms,heart_rate,power_w,cadence,developer_fields)',NULL,false),
    ('ml','analytics_cache','SELECT (user_id,cache_key,computed_at,expires_at,data,xmin), INSERT (user_id,cache_key,computed_at,expires_at,data), UPDATE (computed_at,expires_at,data)','cache_key IN (''clusters'',''readiness'') OR starts_with(cache_key,''changepoints.'')',false),
    ('ml','background_jobs','SELECT (user_id,job_type,status,metadata), INSERT (user_id,job_type), UPDATE (status,progress_current,progress_total,finished_at,error,metadata,updated_at)','job_type = ''photo_clip_embed''',false),
    ('ml','gear','SELECT (user_id,name,type,brand,model,purchase_price,currency,source_document_id), INSERT (id,user_id,name,type,brand,model,created_at,purchase_price,currency,review_status,source_document_id,scope)',NULL,false),
    ('ml','gear_documents','SELECT (id,user_id,extracted_markdown,extracted_text,file_id), UPDATE (extracted_markdown,extracted_data,processing_status,products_found)',NULL,false),
    ('ml','health_daily_summary','SELECT (user_id,calendar_date,resting_heart_rate)',NULL,false),
    ('ml','health_hrv_night_values','SELECT (user_id,ts,rmssd_ms,source_type,calendar_date)',NULL,false),
    ('ml','health_readiness_scores','SELECT (user_id,calendar_date,score,level,hrv_weekly_avg_ms,acwr_pct,hrv_factor_pct,sleep_history_factor_pct,stress_history_factor_pct,recovery_time_factor_pct,source_type)',NULL,false),
    ('ml','health_sleep','SELECT (user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,light_seconds,rem_seconds,score_overall)',NULL,false),
    ('ml','health_snapshots','SELECT (user_id,measured_at_utc,rmssd_ms,time_of_day,source_type,extra_data,metric_meta)',NULL,false),
    ('ml','import_log','SELECT (user_id,status,metadata,created_at,import_type), UPDATE (status,error_msg,duration_ms,metadata)','import_type = ''document''',false),
    ('ml','pmc_daily','SELECT (user_id,date,ctl,acwr_ra,sport_group)',NULL,false),
    ('ml','recording_group_members','SELECT (group_id,activity_id)',NULL,false),
    ('ml','user_daily_features','SELECT (user_id,date,activity_id,feature_key,value_num,computed_at), INSERT (user_id,date,activity_id,feature_key,value_num,value_json,computed_at), UPDATE (value_num,value_json,computed_at)',NULL,false),
    ('ml','user_enrichment_settings','SELECT (user_id,ocr_invoice_prompt,enable_photo_clip_embedding,video_clip_frames)',NULL,false),
    ('ml','user_files','SELECT (id,user_id,file_type,storage_backend,storage_path,content_type,size_bytes,status,updated_at)',NULL,true),
    ('ml','user_readiness_preferences','SELECT (user_id,preferred_source,updated_at)',NULL,false),
    ('ml','users','SELECT (id,locale,birth_date,max_hr_bpm,max_hr_detected_bpm,timezone,purge_started_at,currency)',NULL,false);
UPDATE skadia_rules.routine SET callers=callers||'{ml}' WHERE signature='public.health_hrv_days(uuid,date,date,text,timestamptz)';
UPDATE skadia_rules.existing_view SET readers=readers||'{ml}' WHERE rel IN ('skadia_counted_activities','skadia_activity_recordings');

CREATE OR REPLACE VIEW skadia_rules.logins AS
SELECT id,public.skadia_db_role('skadia_'||id) AS dbrole FROM unnest(ARRAY['api','mapwork','ml']) id;

CREATE OR REPLACE VIEW skadia_rules.login_roles AS
SELECT l.dbrole,i.dbrole AS assumes FROM skadia_rules.logins l
JOIN skadia_rules.identities i ON CASE l.id WHEN 'api' THEN i.id<>'ml' WHEN 'mapwork' THEN i.id='maps' ELSE i.id=l.id END;

-- What a login lacks, as before, and for the service the rights of its role
-- at any time and the path to the views of the time series.
CREATE OR REPLACE VIEW skadia_rules.login_gaps AS
SELECT format('GRANT %I TO %I WITH '||CASE l.id WHEN 'ml' THEN 'INHERIT TRUE, SET FALSE' ELSE 'INHERIT FALSE, SET TRUE' END,w.assumes,w.dbrole) AS command,true AS needed
FROM skadia_rules.login_roles w JOIN skadia_rules.logins l USING (dbrole) WHERE NOT EXISTS (SELECT FROM pg_auth_members m
    WHERE m.member=to_regrole(w.dbrole) AND m.roleid=to_regrole(w.assumes) AND CASE l.id WHEN 'ml' THEN m.inherit_option ELSE m.set_option END)
UNION ALL
SELECT format('GRANT %I TO %I WITH INHERIT TRUE, SET TRUE',l.dbrole,pg_get_userbyid(n.nspowner)),false
FROM skadia_rules.logins l JOIN pg_namespace n ON n.nspname='skadia_rules' WHERE NOT EXISTS (SELECT FROM pg_auth_members m
    WHERE m.roleid=to_regrole(l.dbrole) AND m.member=n.nspowner AND m.inherit_option AND m.set_option)
UNION ALL
SELECT format('GRANT %s ON %s %s TO %I',privilege,kind,CASE WHEN kind='DATABASE' THEN quote_ident(target) ELSE target END,dbrole),needed
FROM skadia_rules.login_rights WHERE NOT held
UNION ALL
SELECT format('ALTER ROLE %I SET search_path=skadia_task, public',l.dbrole),true
FROM skadia_rules.logins l WHERE l.id='ml' AND NOT EXISTS (SELECT FROM pg_db_role_setting s
    WHERE s.setrole=to_regrole(l.dbrole) AND s.setdatabase=0 AND 'search_path=skadia_task, public'=ANY(s.setconfig));

-- The rights of the ML service are new here.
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
    ('mapwork','SET','PARAMETER','zero_damaged_pages'),
    ('ml','CONNECT','DATABASE',current_database()),
    ('ml','EXECUTE','FUNCTION','pg_catalog.set_config(text,text,boolean)')) g(id,privilege,kind,target) USING (id)
CROSS JOIN LATERAL (
    SELECT 'pg_database'::regclass AS classid,d.oid AS objid FROM pg_database d WHERE g.kind='DATABASE' AND d.datname=g.target
    UNION ALL SELECT 'pg_namespace'::regclass,s.oid FROM pg_namespace s WHERE g.kind='SCHEMA' AND s.nspname=g.target
    UNION ALL SELECT 'pg_proc'::regclass,to_regprocedure(g.target)::oid WHERE g.kind='FUNCTION'
    UNION ALL SELECT 'pg_parameter_acl'::regclass,(SELECT p.oid FROM pg_parameter_acl p WHERE p.parname=g.target) WHERE g.kind='PARAMETER') o;
-- New here: the ML service inherits its role instead of assuming it, and like
-- the API it owns nothing.
CREATE OR REPLACE VIEW skadia_rules.login_issues AS
SELECT l.dbrole FROM skadia_rules.logins l LEFT JOIN pg_roles r ON r.rolname=l.dbrole
WHERE r.oid IS NULL OR NOT r.rolcanlogin
    OR r.rolinherit OR r.rolsuper OR r.rolbypassrls OR r.rolreplication OR r.rolcreatedb OR r.rolcreaterole
    OR shobj_description(r.oid,'pg_authid') IS DISTINCT FROM 'Skadia database role for '||current_database()
    OR EXISTS (SELECT FROM pg_auth_members m WHERE m.member=r.oid
        AND (l.id<>'mapwork' OR m.oid NOT IN (SELECT oid FROM skadia_rules.function_members))
        AND (m.admin_option OR CASE l.id WHEN 'ml' THEN m.set_option ELSE m.inherit_option END OR NOT EXISTS (SELECT FROM skadia_rules.login_roles w WHERE w.dbrole=l.dbrole AND to_regrole(w.assumes)=m.roleid)))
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
            WHEN 'o' THEN l.id<>'mapwork' OR d.classid='pg_class'::regclass AND EXISTS (SELECT FROM skadia_rules.class c
                LEFT JOIN skadia_rules.map_data m USING (rel) WHERE to_regclass(c.rel)=d.objid AND m.owned IS NOT TRUE)
            ELSE false END);

DO $$
DECLARE revised text := pg_get_functiondef('skadia_rules.task_rights(skadia_rules.class,boolean)'::regprocedure);
BEGIN
    -- A login that inherits its role is the current user itself.
    IF strpos(revised,$q$lockers := concat_ws(',',lockers,quote_literal(p.dbrole));$q$)=0 THEN RAISE EXCEPTION 'Unexpected definition of skadia_rules.task_rights()'; END IF;
    EXECUTE replace(revised,$q$lockers := concat_ws(',',lockers,quote_literal(p.dbrole));$q$,
        $q$lockers := concat_ws(',',lockers,quote_literal(p.dbrole),(SELECT quote_literal(l.dbrole) FROM logins l WHERE l.id=p.task));$q$);
END
$$;
