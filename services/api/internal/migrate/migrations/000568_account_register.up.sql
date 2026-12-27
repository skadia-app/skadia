-- The register belongs to the installer. It stores logical names so a
-- database restored under a different name can use its own local roles.
CREATE SCHEMA skadia_rules;
REVOKE ALL ON SCHEMA skadia_rules FROM PUBLIC;
SET LOCAL search_path = skadia_rules, public, pg_temp;

CREATE TABLE class (
    rel text PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('own','parent','mixed','shared','series','catalog','system')),
    col name,
    parent text,
    activity_key name,
    predicates jsonb,
    blocked boolean NOT NULL DEFAULT false,
    guarded boolean NOT NULL DEFAULT false,
    fixed name[] NOT NULL DEFAULT '{}',
    directory name[] NOT NULL DEFAULT '{}',
    hidden name[] NOT NULL DEFAULT '{}',
    mutable boolean NOT NULL DEFAULT true,
    CHECK ((kind = 'shared') = (predicates IS NOT NULL)),
    CHECK (kind <> 'parent' OR (col IS NOT NULL AND parent IS NOT NULL))
);

INSERT INTO class(rel, kind, col) VALUES
    ('users','own','id'), ('routing_profiles','mixed','user_id'),
    ('health_monitoring_samples','series','user_id'), ('health_daily_summary','series','user_id'),
    ('health_snapshots','series','user_id'), ('health_hrv_night_values','series','user_id'),
    ('segment_efforts','series','user_id');
UPDATE class SET activity_key='activity_id' WHERE rel='segment_efforts';
-- Streams use the activity key even when storage does not expose a foreign key.
INSERT INTO class(rel,kind,col,parent) VALUES ('activity_streams','series','activity_id','activities');
INSERT INTO class(rel,kind,col,parent)
SELECT child, 'parent', col, parent FROM (VALUES
    ('bike_setups','gear_id','gear'),
    ('chain_rotation_members','group_id','chain_rotation_groups'),
    ('chat_messages','session_id','chat_sessions'),
    ('component_assignments','component_id','gear_components'),
    ('gear_service_events','component_id','gear_components'),
    ('gear_service_intervals','component_id','gear_components'),
    ('route_tags','route_id','planned_routes'),
    ('tag_zones','tag_id','tags'),
    ('workout_steps','workout_id','workouts'),
    ('checkpoint_course_effort_controls','segment_effort_id','segment_efforts')
) AS parents(child,col,parent);

UPDATE class SET guarded=true, fixed='{id,is_admin}', mutable=false,
    directory='{id,username,display_name,is_active,deleted_at}' WHERE rel='users';

-- Declare multi-column links by both ends, including the date of an effort.
CREATE TABLE composite_link (
    child text, columns name[], parent text NOT NULL, keys name[] NOT NULL,
    PRIMARY KEY (child,columns)
);
INSERT INTO composite_link VALUES
    ('gear_components','{user_id,gear_id}','gear','{user_id,id}'),
    ('gear_components','{user_id,parent_component_id}','gear_components','{user_id,id}'),
    ('gear_distinct_pairs','{user_id,gear_a}','gear','{user_id,id}'),
    ('gear_distinct_pairs','{user_id,gear_b}','gear','{user_id,id}'),
    ('workshop_assignment_reviews','{user_id,gear_id}','gear','{user_id,id}'),
    ('workshop_operations','{user_id,request_id}','workshop_requests','{user_id,id}'),
    ('workshop_operations','{user_id,before_id}','workshop_operations','{user_id,id}'),
    ('workshop_operations','{user_id,supersedes}','workshop_operations','{user_id,id}'),
    ('course_version_controls','{segment_version_id,segment_id}','segment_versions','{id,segment_id}'),
    ('checkpoint_course_projection','{active_segment_version_id,segment_id}','segment_versions','{id,segment_id}'),
    ('checkpoint_course_effort_controls','{control_id,segment_version_id}','course_version_controls','{id,segment_version_id}'),
    ('checkpoint_course_effort_controls','{segment_effort_id,segment_effort_started_at,segment_version_id}',
     'segment_efforts','{id,started_at,segment_version_id}');

INSERT INTO class(rel,kind) SELECT unnest(ARRAY[
    'component_type_presets','developer_field_definitions','map_layers','system_layer_visibility',
    'spatial_ref_sys','system_flags','schema_migrations','activity_trait_projection','dem.raster_tiles'
]), 'catalog';
UPDATE class SET hidden='{auth_secret_enc,auth_secret_origins}' WHERE rel='map_layers';
INSERT INTO class(rel,kind) SELECT unnest(ARRAY[
    'server_settings','email_templates','reverse_geocode_cache','llm_backend_state','llm_parameter_rules',
    'llm_system_config','ml_system_settings','skadia_previous_connect','skadia_previous_request_rls','task_workers'
]), 'system';

-- Data from a tool call is separate from authentication and tool authorization.
CREATE TABLE tool_limit (
    rel text PRIMARY KEY,
    hidden name[] NOT NULL DEFAULT '{}',
    deny_read boolean NOT NULL DEFAULT false,
    deny_write boolean NOT NULL DEFAULT false
);
INSERT INTO tool_limit(rel,deny_read,deny_write)
SELECT unnest(ARRAY[
    'auth_codes','auth_audit_log','device_tokens','email_tokens','komoot_credentials','oauth_connections',
    'refresh_tokens','user_api_keys','email_outbox','email_rate_limits','agent_accesses','agent_confirmations',
    'agent_audit_log','agent_rate_limits','chat_write_trust','api_idempotency_keys'
]), true, true;
INSERT INTO tool_limit(rel,hidden,deny_write) VALUES
    ('users','{password_hash}',true),
    ('user_map_layers','{auth_secret_enc,auth_secret_origins}',false),
    ('object_access_grants','{link_token_hash,principal_selector_hash}',true),
    ('object_access_scopes','{}',true),
    ('governance_actor_roles','{}',true),
    ('governance_scopes','{}',true),
    ('governance_scope_target_bindings','{}',true),
    ('segment_recalculation_run_activities','{claim_token}',false);

CREATE TABLE purpose (
    task text NOT NULL CHECK (task ~ '^[a-z]{1,8}$'),
    rel text NOT NULL,
    rights text NOT NULL,
    rows_only text,
    locks boolean NOT NULL DEFAULT false,
    PRIMARY KEY(task,rel)
);
-- Group tables with identical rights. Restrict individual columns and rows below.
INSERT INTO purpose(task,rel,rights)
SELECT task, regexp_split_to_table(btrim(tables, E' \n'), '\s+'), rights FROM (VALUES
    ('signin','SELECT','refresh_tokens user_api_keys email_tokens oauth_connections auth_codes server_settings'),
    ('signin','SELECT, INSERT','auth_audit_log'),
    ('signin','SELECT, INSERT, UPDATE, DELETE','email_rate_limits'),
    ('jobs','SELECT, INSERT, UPDATE, DELETE','
        background_jobs task_workers task_schedules garmin_import_jobs strava_import_jobs osm_import_regions
        gdpr_artifact_reservations segment_recalculation_runs segment_recalculation_run_activities
        segment_recalculation_segment_state workshop_takeover_checks email_outbox agent_confirmations
        activity_derived_recompute_queue counting_changes counting_companion_changes segment_effort_zone_checks
        import_queue import_log'),
    ('jobs','SELECT, INSERT','notifications auth_audit_log'),
    ('jobs','SELECT','workshop_accounts server_settings email_templates system_flags schema_migrations'),
    ('jobs','SELECT (id,name)','segments'),
    ('compare','SELECT','
        activity_tracks activity_fusion_memberships recording_groups recording_group_members gear
        activity_gear_assignments segment_versions segment_version_revisions course_version_controls
        checkpoint_course_projection checkpoint_course_effort_controls segment_leaderboard_equivalence_groups
        segment_leaderboard_equivalence_group_versions object_access_scopes governance_actor_target_projection
        target_places target_regions target_collection_members target_reports target_report_status_events
        target_user_content route_course_publications planned_route_snapshots user_privacy_zones
        best_effort_exclusions activity_value_decisions background_jobs'),
    ('compare','SELECT (id,access_scope_id,principal_kind,principal_user_id,permission,revoked_at)','object_access_grants'),
    ('compare','SELECT, INSERT, UPDATE, DELETE','
        activity_trait_projection segment_efforts target_activity_observations target_overlay_summary_projection
        target_collection_summary_projection target_course_eligibility_projection counting_changes
        counting_companion_changes segment_effort_zone_checks segment_recalculation_runs
        segment_recalculation_run_activities segment_recalculation_segment_state'),
    ('compare','SELECT, UPDATE (effort_count,athlete_count)','segments'),
    ('settings','SELECT','
        server_settings llm_system_config email_templates system_flags geo_offline_cells geo_areas geo_artifacts
        map_layers system_layer_visibility schema_migrations osm_import_regions'),
    ('common','SELECT, INSERT, UPDATE, DELETE','
        reverse_geocode_cache llm_backend_state llm_parameter_rules developer_field_definitions'),
    ('admin','SELECT, INSERT, UPDATE, DELETE','
        server_settings llm_system_config llm_backend_state llm_parameter_rules email_templates map_layers
        system_layer_visibility system_flags task_schedules user_api_keys refresh_tokens email_tokens email_outbox
        email_rate_limits background_jobs task_workers osm_import_regions gdpr_artifact_reservations'),
    ('admin','SELECT, INSERT','auth_audit_log notifications'),
    ('admin','SELECT','
        segment_recalculation_runs segment_recalculation_run_activities garmin_import_jobs strava_import_jobs
        workshop_accounts workshop_takeover_checks schema_migrations user_files user_file_schemas'),
    ('maps','SELECT','schema_migrations'),
    ('removal','SELECT, UPDATE, DELETE','segment_efforts agent_audit_log'),
    ('removal','SELECT, INSERT, UPDATE, DELETE','counting_changes counting_companion_changes'),
    ('removal','SELECT','activities planned_routes'),
    ('upkeep','SELECT','
        activity_developer_apps devices activity_sensors analytics_cache activities activity_tracks
        activity_enrichment_meta activity_photos activity_streams user_files import_queue background_jobs
        developer_field_definitions server_settings schema_migrations activity_derived_recompute_queue
        activity_value_transitions privacy_track_refreshes counting_changes counting_companion_changes segment_effort_zone_checks'),
    ('cleanup','SELECT, DELETE, UPDATE (ip_address)','refresh_tokens auth_audit_log'),
    ('cleanup','SELECT, DELETE','email_tokens auth_codes agent_rate_limits gear_idempotency_keys api_idempotency_keys'),
    ('cleanup','SELECT (id,last_used_at,last_used_ip), UPDATE (last_used_ip)','user_api_keys')
) AS groups(task,rights,tables);

INSERT INTO purpose(task,rel,rights,rows_only,locks) VALUES
    ('signin','users','SELECT (id,username,display_name,email,is_active,is_admin,deleted_at,password_hash,
        email_verified,pending_email,failed_login_count,login_delay_until,password_changed_at,must_change_password,
        pending_approval,registration_source,locale), INSERT',NULL,false),
    ('jobs','users','SELECT (id,deleted_at,is_active,is_admin,locale,timezone,username,display_name)',NULL,true),
    ('compare','users','SELECT (id,username,display_name,is_active,deleted_at)',NULL,false),
    ('compare','activities','SELECT',NULL,true),
    ('compare','target_collections','SELECT',NULL,true),
    ('admin','users','SELECT (id,username,display_name,email,is_admin,is_active,created_at,updated_at,deleted_at,
        email_verified,pending_approval,registration_source,last_login_at,pending_email,must_change_password),
        UPDATE (username,display_name,email,is_admin,is_active,deleted_at,email_verified,pending_approval,
        updated_at,must_change_password,password_hash,password_changed_at)',NULL,false),
    ('removal','users','SELECT (id,deleted_at,purge_started_at)',NULL,false),
    ('upkeep','users','SELECT (id,deleted_at,is_active)',NULL,false),
    ('cleanup','users','SELECT (id,created_at,created_by_ip), UPDATE (created_by_ip)',NULL,false),
    ('maps','users','SELECT (id,username,display_name,deleted_at)',NULL,false),
    ('maps','routing_profiles','SELECT, INSERT, UPDATE, DELETE','user_id IS NULL',false),
    ('maps','task_schedules','SELECT, INSERT, UPDATE, DELETE',$q$starts_with(task_key,'geodata.')$q$,false),
    ('maps','background_jobs','SELECT, INSERT',$q$starts_with(task_key,'geodata.')$q$,true),
    ('maps','notifications','SELECT, INSERT',$q$category = 'geodata'$q$,false),
    ('maps','server_settings','SELECT, INSERT, UPDATE, DELETE',$q$starts_with(key,'geodata.') AND NOT encrypted$q$,false),
    ('maps','system_flags','SELECT, INSERT, UPDATE, DELETE',$q$starts_with(key,'geodata.')$q$,false),
    ('rekey','server_settings','SELECT (key,value,encrypted), UPDATE (value)','encrypted',false),
    ('rekey','map_layers','SELECT (id,auth_secret_enc,auth_secret_origins), UPDATE (auth_secret_enc)',NULL,false),
    ('rekey','llm_system_config','SELECT (role,backend_type,api_base,api_key_enc), UPDATE (api_key_enc)',NULL,false),
    ('rekey','user_map_layers','SELECT (id,user_id,auth_secret_enc,auth_secret_origins), UPDATE (auth_secret_enc)',NULL,false),
    ('rekey','komoot_credentials','SELECT (user_id,encrypted_password), UPDATE (encrypted_password)',NULL,false),
    ('rekey','email_outbox','SELECT (id,recipient_ciphertext,payload_ciphertext),
        UPDATE (recipient_ciphertext,payload_ciphertext)',NULL,false);

-- Keep a signature even for routines reserved to triggers or other clients.
CREATE TABLE routine (signature text PRIMARY KEY, callers text[] NOT NULL DEFAULT '{}');
INSERT INTO routine(signature) SELECT unnest(ARRAY[
    'heatmap_lines_mvt(integer,integer,integer,json)','heatmap_points_mvt(integer,integer,integer,json)',
    'waters_mvt(integer,integer,integer,json)','forests_mvt(integer,integer,integer,json)',
    'summits_mvt(integer,integer,integer,json)','pois_mvt(integer,integer,integer,json)',
    'invalidate_fusion_cache()','workshop_flush_revisions()','workshop_invalidate_statement()',
    'workshop_invalidate_row()','workshop_invalidate_rule_job()','workshop_invalidate_assignment_review()',
    'workshop_takeover_pending()','workshop_takeover_settled()','counting_changes_from_activity()',
    'counting_changes_from_fusion()','counting_changes_from_account()','require_activity_of_rows()',
    'delete_rows_of_activities()','counting_on_automatic_primary()','reopen_recording_group_sports()'
]);
INSERT INTO routine VALUES
    ('skadia_account_active(uuid)','{account,tool_rw,tool_ro}'),
    ('skadia_current_user_can_view_access_scope(uuid)','{account,tool_rw,tool_ro}'),
    ('skadia_accounts_with_visible_segments()','{account,tool_rw,tool_ro}'),
    ('skadia_lift_osm_metadata(bigint)','{account,tool_rw,tool_ro}'),
    ('skadia_register_push_device(text,text,text)','{account}');

CREATE TABLE existing_view (rel text PRIMARY KEY, readers text[] NOT NULL);
INSERT INTO existing_view SELECT rel, '{account,tool_rw,tool_ro}'::text[] FROM unnest(ARRAY[
    'gear_cost_summary','osm_disk_usage','skadia_account_profile','skadia_activity_detail_parent',
    'skadia_activity_detail_stream','skadia_activity_lift_labels','skadia_activity_lift_refs',
    'skadia_activity_measurement_field_catalog','skadia_activity_measurement_fields',
    'skadia_activity_measurement_sources','skadia_activity_measurement_stream',
    'skadia_activity_recording_sources','skadia_activity_zone_profile','skadia_outing_contributions'
]) rel;
INSERT INTO existing_view VALUES
    ('skadia_activity_contributions','{account,tool_rw,tool_ro,compare}'),
    ('skadia_activity_recordings','{account,tool_rw,tool_ro,compare}'),
    ('skadia_counted_activities','{account,tool_rw,tool_ro,compare}'),
    ('skadia_view_grants','{}');

-- Only the map relations in this list are catalogs. A new table does not
-- acquire map rights from its name alone.
CREATE TABLE map_data (rel text PRIMARY KEY);
INSERT INTO map_data SELECT unnest(ARRAY[
    'dem.raster_tiles','geo_area_requests','geo_areas','geo_artifacts','geo_name_gender_cache',
    'geo_offline_cells','geo_offline_garbage','geo_offline_state','geo_sources','osm_boundaries',
    'osm_country_boundary_cells','osm_country_boundary_edges','osm_country_boundary_sources',
    'osm_forests','osm_glaciers','osm_import_regions','osm_landuse','osm_lifts','osm_piste_areas',
    'osm_pistes','osm_pois','osm_railways','osm_route_regions','osm_route_members','osm_routes',
    'osm_waters','osm_waterways','osm_way_regions','osm_ways','osm_wetlands'
]);
INSERT INTO class(rel,kind) SELECT rel,'catalog' FROM map_data WHERE rel NOT IN ('geo_area_requests','dem.raster_tiles');
INSERT INTO purpose(task,rel,rights)
SELECT 'maps',rel,'SELECT, INSERT, UPDATE, DELETE' FROM map_data;

-- A partition is storage for a registered time series. Its copied
-- constraints do not change the links between application tables.
CREATE VIEW application_schemas AS
SELECT oid FROM pg_namespace WHERE nspname !~ '^(pg_|information_schema$|_timescaledb|timescaledb_)';

CREATE VIEW series_partitions AS
SELECT r.rel,i.inhrelid AS part FROM pg_inherits i JOIN pg_class parent ON parent.oid=i.inhparent
JOIN class r ON r.rel=parent.relname::text AND r.kind='series'
WHERE parent.relnamespace='public'::regnamespace;

CREATE VIEW application_relations AS
SELECT c.oid,c.relname,c.relnamespace,c.relkind,c.relowner,c.relrowsecurity,c.relforcerowsecurity,c.relacl,c.reloptions
FROM pg_class c JOIN application_schemas n ON n.oid=c.relnamespace
WHERE NOT EXISTS (SELECT FROM series_partitions WHERE part=c.oid);

CREATE VIEW application_foreign_keys AS
SELECT f.oid,f.conname,f.conrelid,f.confrelid,f.conkey,f.confkey
FROM pg_constraint f
JOIN application_relations source ON source.oid=f.conrelid
JOIN application_relations target ON target.oid=f.confrelid
WHERE f.contype='f';

CREATE VIEW ordinary_tables AS
SELECT c.* FROM application_relations c WHERE c.relnamespace='public'::regnamespace AND c.relkind IN ('r','p')
    AND c.relname::text=quote_ident(c.relname) AND NOT EXISTS (SELECT FROM timescaledb_information.hypertables
        WHERE hypertable_schema='public' AND hypertable_name=c.relname);

-- These objects remain unavailable to application roles until classified.
-- The same inventory is a mandatory check for migrations.
CREATE VIEW registration_issues AS
SELECT c.oid::regclass::text rel,format('Register a class for %s.',c.oid::regclass) advice
FROM application_relations c
WHERE c.relnamespace IN ('public'::regnamespace,'dem'::regnamespace) AND c.relkind IN ('r','p','f')
    AND NOT EXISTS (SELECT FROM class r WHERE to_regclass(r.rel)=c.oid)
    AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_class'::regclass AND d.objid=c.oid AND d.deptype='e')
UNION ALL
SELECT rel,format('Missing view public.%I.',rel) FROM existing_view WHERE to_regclass(format('public.%I',rel)) IS NULL
UNION ALL
SELECT signature,format('Missing function %s.',signature) FROM routine WHERE to_regprocedure(signature) IS NULL
UNION ALL
SELECT rel,format('Remove the register entry for missing table %s.',rel) FROM class WHERE to_regclass(rel) IS NULL
UNION ALL
SELECT rel,format('Register the correct time series class for %s.',rel) FROM class
WHERE (kind='series') IS DISTINCT FROM EXISTS (SELECT FROM timescaledb_information.hypertables
    WHERE hypertable_schema='public' AND hypertable_name=rel)
UNION ALL
SELECT r.rel,format('Register the parent link for %s.',r.rel) FROM class r WHERE r.kind='parent'
    AND NOT EXISTS (SELECT FROM application_foreign_keys f JOIN pg_attribute a ON a.attrelid=f.conrelid AND a.attnum=f.conkey[1]
        WHERE f.conrelid=to_regclass(r.rel) AND f.confrelid=to_regclass(r.parent) AND a.attname=r.col)
UNION ALL
SELECT r.rel,format('Classify reference %I on %s and its target.',f.conname,r.rel)
FROM application_foreign_keys f JOIN class r ON to_regclass(r.rel)=f.conrelid
WHERE NOT EXISTS (SELECT FROM class p WHERE to_regclass(p.rel)=f.confrelid)
   OR cardinality(f.conkey)>1 AND NOT EXISTS (
        SELECT FROM composite_link l WHERE l.child=r.rel AND to_regclass(l.parent)=f.confrelid
        AND l.columns=ARRAY(SELECT attname FROM unnest(f.conkey) i JOIN pg_attribute
            ON attrelid=f.conrelid AND attnum=i ORDER BY array_position(f.conkey,i))
        AND l.keys=ARRAY(SELECT attname FROM unnest(f.confkey) i JOIN pg_attribute
            ON attrelid=f.confrelid AND attnum=i ORDER BY array_position(f.confkey,i)));

CREATE FUNCTION register_tables(shared jsonb) RETURNS text[]
LANGUAGE plpgsql SET search_path = pg_catalog, skadia_rules, public, pg_temp AS $body$
DECLARE
    problem text; blocked_names text[]; issues text[];
    optional_maps constant text[] := ARRAY['osm2pgsql_properties','osm_ways_noded'];
BEGIN
    INSERT INTO class(rel,kind,predicates)
    SELECT key,'shared',value FROM jsonb_each(shared)
    WHERE NOT EXISTS (SELECT FROM class c WHERE c.rel=key AND c.predicates=value)
    ON CONFLICT (rel) DO UPDATE SET predicates = excluded.predicates
    WHERE class.kind = 'shared' AND class.predicates IS DISTINCT FROM excluded.predicates;

    DELETE FROM class WHERE rel=ANY(optional_maps) AND kind='system' AND to_regclass(rel) IS NULL;
    INSERT INTO class(rel,kind) SELECT relname,'system' FROM ordinary_tables WHERE relname=ANY(optional_maps)
    ON CONFLICT DO NOTHING;
    INSERT INTO class(rel,kind,col)
    SELECT c.relname,'own','user_id' FROM ordinary_tables c JOIN pg_attribute a ON a.attrelid=c.oid
    WHERE a.attname='user_id' AND NOT a.attisdropped AND a.atttypid IN ('uuid'::regtype,'text'::regtype,'varchar'::regtype)
    ON CONFLICT DO NOTHING;
    INSERT INTO class(rel,kind,col,parent)
    SELECT c.relname,'parent','activity_id','activities'
    FROM ordinary_tables c JOIN application_foreign_keys f ON f.conrelid=c.oid
    JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=f.conkey[1]
    WHERE cardinality(f.conkey)=1
      AND f.confrelid='public.activities'::regclass AND a.attname='activity_id'
    ON CONFLICT DO NOTHING;

    UPDATE class SET guarded=true WHERE kind IN ('series','shared') AND NOT guarded;

    INSERT INTO purpose(task,rel,rights)
    SELECT 'removal',rel,CASE WHEN rel IN ('target_collection_summary_projection','target_overlay_summary_projection')
        THEN 'SELECT, INSERT, UPDATE, DELETE' ELSE 'SELECT, UPDATE, DELETE' END
    FROM class WHERE kind='shared' ON CONFLICT DO NOTHING;

    SELECT string_agg(rel,', ' ORDER BY rel) INTO problem
    FROM class WHERE to_regclass(rel) IS NOT NULL AND (kind='shared') IS DISTINCT FROM (shared ? rel);
    IF problem IS NOT NULL THEN RAISE EXCEPTION 'Align shared predicates with registered classes for %.', problem; END IF;

    SELECT string_agg(DISTINCT rel,', ') INTO problem
    FROM (SELECT rel FROM purpose UNION SELECT rel FROM tool_limit) registered
    WHERE NOT EXISTS (SELECT FROM class c WHERE c.rel=registered.rel);
    IF problem IS NOT NULL THEN RAISE EXCEPTION 'Register a class or remove obsolete grants for %.', problem; END IF;

    SELECT string_agg(r.rel || '.' || colname,', ') INTO problem
    FROM class r CROSS JOIN LATERAL (
        SELECT jsonb_array_elements_text(r.predicates->'content') AS colname
        UNION SELECT jsonb_array_elements_text(r.predicates->'fixed')
        UNION SELECT jsonb_array_elements_text(r.predicates->'once')
        UNION SELECT jsonb_array_elements_text(r.predicates->'initial')
        UNION SELECT r.activity_key::text WHERE r.activity_key IS NOT NULL
        UNION SELECT jsonb_object_keys(r.predicates->'closing')
        UNION SELECT unnest(hidden)::text FROM tool_limit l WHERE l.rel=r.rel
        UNION SELECT r.col::text WHERE r.col IS NOT NULL
    ) cols
    WHERE to_regclass(r.rel) IS NOT NULL AND NOT EXISTS (SELECT FROM pg_attribute
        WHERE attrelid=to_regclass(r.rel) AND attname=colname AND NOT attisdropped);
    IF problem IS NOT NULL THEN RAISE EXCEPTION 'Update registered columns for % before installing rules.', problem; END IF;

    SELECT array_agg(DISTINCT rel),array_agg(DISTINCT advice) INTO blocked_names,issues FROM registration_issues;
    UPDATE class SET blocked=coalesce(rel=ANY(blocked_names),false)
        WHERE blocked<>coalesce(rel=ANY(blocked_names),false);
    RETURN coalesce(issues,'{}');
END
$body$;
