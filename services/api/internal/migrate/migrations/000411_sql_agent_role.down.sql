-- Revert dedicated skadia_sql_agent role, grants, function revocations, and
-- new RLS policies on segments, workouts, and workout_steps.

DROP POLICY IF EXISTS sql_agent_isolation ON gear_service_intervals;
DROP POLICY IF EXISTS sql_agent_isolation ON gear_service_events;
DROP POLICY IF EXISTS sql_agent_isolation ON gear_components;

DROP POLICY IF EXISTS sql_agent_isolation ON activity_sensors;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_enrichments;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_weather;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_tags;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_rr_intervals;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_stops;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_geo_tags;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_climbs;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_detected_laps;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_intervals;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_splits;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_laps;

DROP POLICY IF EXISTS sql_agent_isolation ON devices;
DROP POLICY IF EXISTS sql_agent_isolation ON automation_rules;
DROP POLICY IF EXISTS sql_agent_isolation ON planned_routes;
DROP POLICY IF EXISTS sql_agent_isolation ON tags;
DROP POLICY IF EXISTS sql_agent_isolation ON user_daily_features;
DROP POLICY IF EXISTS sql_agent_isolation ON pmc_daily;
DROP POLICY IF EXISTS sql_agent_isolation ON segment_efforts;
DROP POLICY IF EXISTS sql_agent_isolation ON gear;
DROP POLICY IF EXISTS sql_agent_isolation ON health_daily_summary;
DROP POLICY IF EXISTS sql_agent_isolation ON health_weight_entries;
DROP POLICY IF EXISTS sql_agent_isolation ON health_sleep;
DROP POLICY IF EXISTS sql_agent_isolation ON health_snapshots;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_gear_assignments;
DROP POLICY IF EXISTS sql_agent_isolation ON activity_photos;
DROP POLICY IF EXISTS sql_agent_isolation ON activities;

DROP POLICY IF EXISTS user_isolation_via_workout ON workout_steps;
DROP POLICY IF EXISTS user_isolation_direct ON workouts;
ALTER TABLE workout_steps DISABLE ROW LEVEL SECURITY;
ALTER TABLE workouts DISABLE ROW LEVEL SECURITY;
REVOKE SELECT ON workouts, workout_steps FROM skadia_readonly;

DROP POLICY IF EXISTS user_isolation_segments ON segments;
ALTER TABLE segments DISABLE ROW LEVEL SECURITY;

DO $$
DECLARE
    fn TEXT;
BEGIN
    BEGIN
        GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO PUBLIC;
        FOR fn IN
            SELECT p.oid::regprocedure::text
            FROM pg_proc p
            JOIN pg_namespace n ON n.oid = p.pronamespace
            WHERE n.nspname = 'pg_catalog'
              AND (
                  p.proname IN ('ts_stat', 'ts_rewrite')
                  OR p.proname LIKE '%\_to\_xml%' ESCAPE '\'
              )
        LOOP
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO PUBLIC', fn);
        END LOOP;
    EXCEPTION WHEN insufficient_privilege THEN
        RAISE NOTICE 'skadia_sql_agent down: skipping pg_catalog function execute restore due to insufficient privilege: %', SQLERRM;
    END;
END
$$;

DO $$
DECLARE
    tbl TEXT;
BEGIN
    IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'skadia_sql_agent') THEN
        REVOKE SELECT ON
            activities,
            activity_photos,
            activity_gear_assignments,
            health_snapshots,
            health_sleep,
            health_weight_entries,
            health_daily_summary,
            gear,
            segment_efforts,
            pmc_daily,
            user_daily_features,
            tags,
            planned_routes,
            automation_rules,
            devices,
            activity_laps,
            activity_splits,
            activity_intervals,
            activity_detected_laps,
            activity_climbs,
            activity_geo_tags,
            activity_stops,
            activity_rr_intervals,
            activity_tags,
            activity_weather,
            activity_enrichments,
            activity_sensors,
            gear_components,
            gear_service_events,
            gear_service_intervals,
            segments,
            workouts,
            workout_steps
        FROM skadia_sql_agent;

        FOREACH tbl IN ARRAY ARRAY[
            'osm_pois',
            'osm_ways',
            'osm_pistes',
            'osm_glaciers',
            'osm_wetlands',
            'osm_routes',
            'osm_import_regions'
        ] LOOP
            IF to_regclass('public.' || tbl) IS NOT NULL THEN
                EXECUTE format('REVOKE SELECT ON TABLE public.%I FROM skadia_sql_agent', tbl);
            END IF;
        END LOOP;

        IF to_regprocedure('public.skadia_current_user_can_view_access_scope(uuid)') IS NOT NULL THEN
            REVOKE EXECUTE ON FUNCTION public.skadia_current_user_can_view_access_scope(UUID)
                FROM skadia_readonly, skadia_sql_agent;
        END IF;

        REVOKE USAGE ON SCHEMA public FROM skadia_sql_agent;
        REVOKE skadia_sql_agent FROM skadia_readonly;
    END IF;
END
$$;

DROP FUNCTION IF EXISTS public.skadia_current_user_can_view_access_scope(UUID);

DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'skadia_sql_agent') THEN
        RETURN;
    END IF;

    -- Roles are shared by all databases of the cluster. Keep the role when
    -- another database still grants it privileges.
    BEGIN
        DROP ROLE skadia_sql_agent;
    EXCEPTION WHEN dependent_objects_still_exist THEN
        RAISE NOTICE 'skadia_sql_agent is still referenced by another database; role kept: %', SQLERRM;
    END;
END
$$;
