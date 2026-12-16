-- Match the complete executable definition. Leave names, activation,
-- evaluation history and the activities themselves untouched.
DO $$
DECLARE
    previous_uid text := COALESCE(current_setting('app.current_user_id', true), '');
    uid uuid;
BEGIN
    FOR uid IN SELECT id FROM users ORDER BY id LOOP
        PERFORM set_config('app.current_user_id', uid::text, true);
        UPDATE automation_rules r
           SET conditions = d.previous_conditions, trigger_event = d.previous_trigger,
               version = r.version + 1, updated_at = now()
          FROM tags t, (VALUES
              ('frost', -98, 'on_import', 'on_enrichment_complete',
               '[{"field":"min_temperature_c","op":"lte","value":0}]'::jsonb,
               '[{"field":"effective_min_temp_c","op":"lte","value":0}]'::jsonb),
              ('nacht', -97, 'on_import', 'on_import',
               '[{"field":"sun_elevation","op":"lte","value":-6}]'::jsonb,
               '[{"field":"time_of_day","op":"contains","value":["nacht","astronomische-daemmerung","nautische-daemmerung"]}]'::jsonb)
          ) AS d(code, priority, previous_trigger, current_trigger, previous_conditions, current_conditions)
         WHERE r.user_id = uid AND r.is_system AND r.system_type = d.code
           AND t.user_id = uid AND t.is_system AND t.system_code = d.code
           AND r.priority = d.priority AND r.trigger_event = d.current_trigger
           AND r.conditions_logic = 'and' AND NOT r.stop_on_match AND NOT r.apply_retroactively
           AND (r.condition_groups IS NULL OR r.condition_groups IN ('[]'::jsonb, 'null'::jsonb))
           AND (r.branches IS NULL OR r.branches IN ('[]'::jsonb, 'null'::jsonb))
           AND r.conditions = d.current_conditions
           AND r.actions = jsonb_build_array(jsonb_build_object(
               'action', 'add_tag', 'params', jsonb_build_object('tag_id', t.id::text)));
    END LOOP;
    PERFORM set_config('app.current_user_id', previous_uid, true);
END $$;
