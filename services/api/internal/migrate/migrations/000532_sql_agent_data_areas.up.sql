-- Free queries of the assistant read only the data areas the user opened to
-- it. app.sql_agent_areas carries them as a comma-separated list; without it
-- the SQL agent role reads no row of these tables. The policies are
-- restrictive, so they narrow the existing policies that bind rows to a user.
--
-- The readonly role inherits from the SQL agent role, and a policy applies to
-- every member of its target role. The comparison with current_user keeps all
-- other readers of the readonly pool unaffected.
--
-- The condition names a column of the table on purpose. A condition without one
-- is checked once above the scan, and TimescaleDB cannot plan SELECT DISTINCT
-- over many chunks with such a step ("unsupported subplan type for SkipScan").
-- That would hit every reader of the readonly pool. The column is the one that
-- already binds the row to the user and is never null.
--
-- Table and area must match sqlTableAreas in internal/agent/read_scopes.go.
DO $$
DECLARE
    agent_role name := public.skadia_db_role('skadia_sql_agent');
    entry record;
    owner_column name;
BEGIN
    -- Policy expressions run with the rights of the reader.
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.skadia_db_role(text, text) TO %I, %I',
                   public.skadia_db_role('skadia_readonly'), agent_role);

    FOR entry IN
        SELECT area, unnest(tables) AS table_name
        FROM (VALUES
            ('activities', ARRAY[
                'activities', 'activity_laps', 'activity_splits', 'activity_intervals',
                'activity_detected_laps', 'activity_climbs', 'activity_geo_tags', 'activity_stops',
                'activity_rr_intervals', 'activity_tags', 'activity_weather', 'activity_enrichments',
                'activity_sensors', 'activity_value_decisions', 'segments', 'segment_efforts',
                'devices', 'workouts', 'workout_steps']),
            ('health', ARRAY[
                'health_snapshots', 'health_sleep', 'health_weight_entries', 'health_daily_summary',
                'pmc_daily', 'user_daily_features']),
            ('gear', ARRAY[
                'gear', 'gear_components', 'gear_service_events', 'gear_service_intervals',
                'activity_gear_assignments']),
            ('photos', ARRAY['activity_photos']),
            ('tags', ARRAY['tags', 'automation_rules']),
            ('routes', ARRAY['planned_routes'])
        ) AS areas(area, tables)
    LOOP
        SELECT attname INTO STRICT owner_column
        FROM pg_attribute
        WHERE attrelid = format('public.%I', entry.table_name)::regclass AND attnotnull
          AND attname IN ('user_id', 'activity_id', 'component_id', 'workout_id', 'created_by')
        ORDER BY array_position(ARRAY['user_id', 'activity_id', 'component_id', 'workout_id', 'created_by'], attname::text)
        LIMIT 1;
        EXECUTE format(
            'CREATE POLICY %I ON public.%I AS RESTRICTIVE FOR SELECT TO %I USING (
                 CASE WHEN (SELECT current_user <> public.skadia_db_role(''skadia_sql_agent'')
                                OR %L = ANY (string_to_array(current_setting(''app.sql_agent_areas'', true), '','')))
                      THEN %I IS NOT NULL ELSE false END)',
            'sql_agent_area_' || entry.area, entry.table_name, agent_role, entry.area, owner_column);
    END LOOP;
END
$$;
