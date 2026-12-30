-- The assistant writes only the columns its tools need. Each table lists
-- them. Without an entry the assistant writes nothing in the table.
ALTER TABLE skadia_rules.tool_limit
    ADD COLUMN insert_columns name[] NOT NULL DEFAULT '{}',
    ADD COLUMN update_columns name[] NOT NULL DEFAULT '{}',
    ADD COLUMN may_delete boolean NOT NULL DEFAULT false,
    DROP COLUMN deny_write;
INSERT INTO skadia_rules.tool_limit(rel, insert_columns, update_columns, may_delete) VALUES
    ('activities', '{}', '{title,title_is_manual,description,sport_type,sub_type,sport_type_is_manual,
        sport_conflict_pending,is_indoor,is_electric,is_commute,is_virtual,tags}', false),
    ('activity_gear_assignments', '{user_id,activity_id,gear_id,role_key,source}', '{role_key,source,updated_at,
        slot_key,quantity,attributes,start_offset_s,end_offset_s,distance_m_override,moving_time_s_override}', true),
    ('activity_gear_removals', '{activity_id,gear_id}', '{}', true),
    ('activity_tag_removals', '{activity_id,tag_id,removed_at}', '{}', true),
    ('activity_tags', '{activity_id,tag_id,assigned_by}', '{tag_id}', true),
    ('automation_rules', '{user_id,name,priority,conditions,conditions_logic,condition_groups,actions,trigger_event,
        stop_on_match,apply_retroactively,branches,is_active}', '{name,priority,conditions,conditions_logic,
        condition_groups,actions,trigger_event,stop_on_match,apply_retroactively,branches,is_active,version,updated_at,
        last_warning_at,last_warning_code,last_warning_message}', true),
    ('chain_rotation_groups', '{user_id,gear_id,name,swap_interval_km,swap_interval_hm,swap_interval_metric_key,
        swap_interval_value}', '{}', false),
    ('chain_rotation_members', '{group_id,component_id,position,is_active}', '{}', false),
    ('component_assignments', '{component_id,gear_id,installed_at}', '{removed_at}', false),
    ('gear', '{user_id,id,currency,name,type,scope,sub_type,brand,model,purchased_at,applicable_sport_predicates,notes,
        attributes,modifiers,weight_g}', '{name,type,scope,sub_type,brand,model,purchased_at,
        applicable_sport_predicates,notes,attributes,modifiers,weight_g,garmin_type_settled,status,is_retired,
        retired_at,total_distance_m,total_time_s,total_moving_time_s,total_activities,total_elevation_gain_m,
        total_elevation_loss_m}', false),
    ('gear_components', '{user_id,id,gear_id,parent_component_id,slot_key,purchase_price,is_retired,status,name,type,
        type_key,preset_gear_type_key,brand,model,purchase_date,notes,attributes,weight_g,serial_number}', '{gear_id,
        parent_component_id,slot_key,installed_at,removed_at,status,is_retired,total_distance_m,total_time_s,
        total_moving_time_s,total_activities,total_elevation_gain_m,total_elevation_loss_m,name,type,type_key,
        preset_gear_type_key,brand,model,purchase_date,notes,attributes,weight_g,serial_number}', false),
    ('gear_service_events', '{component_id,interval_id,performed_at,distance_at_m,description,cost,notes,
        metric_snapshot}', '{}', false),
    ('gear_service_intervals', '{}', '{last_service_at,last_service_metric_value,last_service_distance_m}', false),
    ('health_sleep', '{}', '{sleep_start_utc,sleep_end_utc,deep_seconds,light_seconds,rem_seconds,awake_seconds,
        score_overall,score_quality,score_duration,score_deep,score_rem,respiration_avg,awake_count,restless_moments,
        avg_sleep_stress,source_type,extra_data,score_light,score_awake_time,score_awakenings,score_combined_awake,
        score_restlessness,score_interruptions,score_recovery,metric_meta}', false),
    ('health_snapshots', '{user_id,measured_at_utc,rmssd_ms,sdrr_ms,avg_heart_rate_bpm,spo2_pct,respiration_brpm,
        stress_level,title,time_of_day,source_type,extra_data,metric_meta}', '{rmssd_ms,sdrr_ms,avg_heart_rate_bpm,
        spo2_pct,respiration_brpm,stress_level,title,time_of_day,source_type,extra_data,metric_meta}', false),
    ('health_weight_entries', '{user_id,measured_at_utc,weight_g,bmi,body_fat_pct,muscle_mass_g,bone_mass_g,
        source_type,extra_data,percent_hydration,visceral_fat_mass_g,basal_met,active_met,physique_rating,
        metabolic_age,visceral_fat_rating,subcutaneous_fat_pct,protein_pct,skeletal_muscle_pct,lean_body_mass_g,
        total_body_water_l,metric_meta}', '{weight_g,bmi,body_fat_pct,muscle_mass_g,bone_mass_g,source_type,extra_data,
        percent_hydration,visceral_fat_mass_g,basal_met,active_met,physique_rating,metabolic_age,visceral_fat_rating,
        subcutaneous_fat_pct,protein_pct,skeletal_muscle_pct,lean_body_mass_g,total_body_water_l,metric_meta}', false),
    ('planned_routes', '{user_id,name,description,sport_type,difficulty,profile,geometry,waypoints,segments,
        total_distance_m,total_elevation_gain,total_elevation_loss,estimated_time_min,time_override,auto_tag,
        source_platform,source_id,source_url,geometry_hash,elevation_profile,enrichment,routing_engine,
        route_schema_version,sub_type,is_electric,is_indoor,is_virtual,is_commute}', '{}', false),
    ('route_tags', '{route_id,tag_id}', '{}', true),
    ('routing_profiles', '{user_id,name,base_profile,sport_types,predicates,modifier_filters,config,source}', '{}',
        false),
    ('tag_zones', '{}', '{tag_id,updated_at}', false),
    ('tags', '{user_id,name,color,text_color,is_auto,conditions,condition_groups,conditions_logic,description,lat,lng,
        category,is_system,system_code}', '{name,color,text_color,is_auto,conditions,condition_groups,conditions_logic,
        description,lat,lng,category,has_automation}', true),
    ('workshop_accounts', '{user_id,last_part_number}', '{last_part_number,zone}', false),
    ('workshop_assignment_reviews', '{}', '{}', true),
    ('workshop_operations', '{user_id,id,request_id,sequence,effective_at,extra_ns,kind,version,source,target_kind,
        target_id,payload,supersedes,before_id}', '{}', false),
    ('workshop_requests', '{user_id,id,operation_count,body_hash,digest,result}', '{}', false);

-- An entry that cannot be granted keeps its table closed until it is corrected.
CREATE VIEW skadia_rules.write_limit_issues AS
SELECT l.rel, format('Remove column %I of %s from the assistant''s write columns.', listed, l.rel) advice
FROM skadia_rules.tool_limit l JOIN skadia_rules.class r USING (rel)
CROSS JOIN LATERAL unnest(l.insert_columns || l.update_columns) listed
WHERE to_regclass(l.rel) IS NOT NULL AND (listed = ANY(r.hidden || l.hidden)
    OR (listed = ANY(l.update_columns) AND listed = ANY(r.fixed))
    OR NOT EXISTS (SELECT FROM pg_attribute
        WHERE attrelid = to_regclass(l.rel) AND attname = listed AND NOT attisdropped))
UNION ALL
SELECT l.rel, format('Remove the assistant''s write columns of %s.', l.rel)
FROM skadia_rules.tool_limit l JOIN skadia_rules.class r USING (rel)
WHERE (cardinality(l.insert_columns || l.update_columns) > 0 OR l.may_delete)
    AND (l.deny_read OR r.kind IN ('system', 'catalog') OR r.predicates->>'write' IS NOT DISTINCT FROM 'false'
        OR (NOT r.mutable AND (cardinality(l.insert_columns) > 0 OR l.may_delete)));
DO $$
BEGIN
    EXECUTE format('CREATE OR REPLACE VIEW skadia_rules.registration_issues AS %s UNION ALL SELECT rel, advice FROM skadia_rules.write_limit_issues',
        rtrim(pg_get_viewdef('skadia_rules.registration_issues'::regclass), E'; \n'));
END
$$;

DO $$
DECLARE
    original text := pg_get_functiondef('skadia_rules.account_table_rights(skadia_rules.class)'::regprocedure);
    revised text; item record;
BEGIN
    revised := original;
    FOR item IN SELECT * FROM (VALUES
        ($q$IF actor.id<>'tool_ro' AND r.kind<>'catalog' AND r.predicates->>'write' IS DISTINCT FROM 'false' AND (actor.id='account' OR NOT coalesce(lim.deny_write,false)) THEN$q$,
         $q$IF actor.id='account' AND r.kind<>'catalog' AND r.predicates->>'write' IS DISTINCT FROM 'false' THEN$q$),
        ($q$        EXECUTE format('GRANT %s ON %s TO %I',rights,tab,actor.dbrole);$q$,
         $q$        IF actor.id='tool_rw' THEN
            rights := concat_ws(', ',rights,
                'INSERT ('||(SELECT string_agg(quote_ident(c),',') FROM unnest(lim.insert_columns) c)||')',
                'UPDATE ('||(SELECT string_agg(quote_ident(c),',') FROM unnest(lim.update_columns) c)||')',
                CASE WHEN lim.may_delete THEN 'DELETE' END);
        END IF;
        EXECUTE format('GRANT %s ON %s TO %I',rights,tab,actor.dbrole);$q$)
    ) AS change(old_text, new_text) LOOP
        IF position(item.old_text IN revised) = 0 THEN
            RAISE EXCEPTION 'Unexpected rights of the account roles: %', item.old_text;
        END IF;
        revised := replace(revised, item.old_text, item.new_text);
    END LOOP;
    EXECUTE revised;
END
$$;

-- Every table gets its rights again with the next installation step.
DELETE FROM skadia_rules.applied;
