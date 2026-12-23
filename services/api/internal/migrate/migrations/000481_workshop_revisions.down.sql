DO $$
DECLARE
    source text;
BEGIN
    FOREACH source IN ARRAY ARRAY[
        'activities', 'activity_gear_assignments', 'automation_rules', 'gear_rule_action_state',
        'gear', 'gear_components', 'gear_component_swap_events', 'gear_documents',
        'gear_schema_definitions', 'chain_rotation_groups'
    ] LOOP
        EXECUTE format('DROP TRIGGER workshop_insert ON %I', source);
        EXECUTE format('DROP TRIGGER workshop_delete ON %I', source);
        EXECUTE format('DROP TRIGGER workshop_update ON %I', source);
    END LOOP;
    FOREACH source IN ARRAY ARRAY[
        'component_assignments', 'gear_service_events', 'gear_service_intervals',
        'chain_rotation_members', 'bike_setups', 'background_jobs'
    ] LOOP
        EXECUTE format('DROP TRIGGER workshop_source ON %I', source);
    END LOOP;
END $$;

DROP FUNCTION workshop_invalidate_rule_job();
DROP FUNCTION workshop_invalidate_row();
DROP FUNCTION workshop_invalidate_statement();
DROP FUNCTION workshop_invalidate(uuid[]);
DROP TABLE workshop_invalidations;
DROP FUNCTION workshop_flush_revisions();
