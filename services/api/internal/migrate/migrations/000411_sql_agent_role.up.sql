-- Dedicated NOLOGIN role for the SQL Agent (run_sql).
-- Enforces defense-in-depth at the database layer: skadia_sql_agent holds
-- SELECT privileges strictly on the 40 tables allowed by TableWhitelist and
-- never inherits skadia_readonly grants on unscoped tables (activity_streams,
-- gear_documents, analytics_cache, background_jobs, etc.).

DO $$
BEGIN
    CREATE ROLE skadia_sql_agent NOLOGIN;
EXCEPTION WHEN duplicate_object THEN
    NULL;
END
$$;

-- Note: statement_timeout on a NOLOGIN role does not apply via SET LOCAL ROLE;
-- connection-level statement_timeout='5000' from skadia_readonly remains active.
ALTER ROLE skadia_sql_agent SET statement_timeout = '5000';
GRANT USAGE ON SCHEMA public TO skadia_sql_agent;
GRANT skadia_sql_agent TO skadia_readonly;

-- Defense-in-depth at the database layer: prevent skadia_sql_agent from
-- invoking set_config (which could alter app.current_user_id or reset role
-- back to skadia_readonly) or PostgreSQL dynamic-SQL functions (ts_stat,
-- ts_rewrite, *_to_xml*). Re-grant set_config to skadia_readonly and the
-- current migration role so normal RLS setup (before SET LOCAL ROLE) works.
-- Guarded with insufficient_privilege for non-superuser managed PostgreSQL.
DO $$
DECLARE
    fn TEXT;
BEGIN
    BEGIN
        REVOKE EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) FROM PUBLIC;
        GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO skadia_readonly;
        EXECUTE format('GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO %I', current_user);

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
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', fn);
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', fn, current_user);
        END LOOP;
    EXCEPTION WHEN insufficient_privilege THEN
        RAISE NOTICE 'skadia_sql_agent: skipping pg_catalog function execute revocations due to insufficient privilege: %', SQLERRM;
    END;
END
$$;

-- SECURITY DEFINER helper for shared segments RLS.
-- Reads app.current_user_id strictly from session context (never from a caller
-- parameter) so skadia_readonly and skadia_sql_agent never need direct SELECT
-- grants on object_access_scopes or object_access_grants.
CREATE OR REPLACE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id UUID)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM public.object_access_scopes s
        JOIN public.object_access_grants g ON g.access_scope_id = s.id
        WHERE s.id = p_access_scope_id
          AND s.revoked_at IS NULL
          AND g.revoked_at IS NULL
          AND g.principal_kind = 'user'
          AND g.principal_user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
          AND g.permission = 'view'
    );
$$;

REVOKE ALL ON FUNCTION public.skadia_current_user_can_view_access_scope(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.skadia_current_user_can_view_access_scope(UUID) TO skadia_readonly, skadia_sql_agent;

-- 1. Enable RLS on segments matching the canonical app visibility contract
-- (public, owner, or active shared user view grant; private segments stay hidden).
GRANT SELECT ON segments TO skadia_sql_agent;
ALTER TABLE segments ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS user_isolation_segments ON segments;
CREATE POLICY user_isolation_segments ON segments
    FOR SELECT TO skadia_readonly, skadia_sql_agent
    USING (
        visibility = 'public'
        OR created_by = NULLIF(current_setting('app.current_user_id', true), '')::uuid
        OR (
            visibility = 'shared'
            AND access_scope_id IS NOT NULL
            AND public.skadia_current_user_can_view_access_scope(access_scope_id)
        )
    );

-- 2. Enable RLS and grant SELECT on workouts and workout_steps
GRANT SELECT ON workouts, workout_steps TO skadia_readonly, skadia_sql_agent;
ALTER TABLE workouts ENABLE ROW LEVEL SECURITY;
ALTER TABLE workout_steps ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS user_isolation_direct ON workouts;
CREATE POLICY user_isolation_direct ON workouts
    FOR SELECT TO skadia_readonly, skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

DROP POLICY IF EXISTS user_isolation_via_workout ON workout_steps;
CREATE POLICY user_isolation_via_workout ON workout_steps
    FOR SELECT TO skadia_readonly, skadia_sql_agent
    USING (
        workout_id IN (
            SELECT id FROM public.workouts
            WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
        )
    );

-- 3. Grant SELECT, ensure RLS is enabled, and create explicit RLS policies for
-- skadia_sql_agent on the remaining 30 user-isolated tables in TableWhitelist.
-- 3a. Direct user_id tables (15)
GRANT SELECT ON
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
    devices
TO skadia_sql_agent;

ALTER TABLE activities ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_photos ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_gear_assignments ENABLE ROW LEVEL SECURITY;
ALTER TABLE health_snapshots ENABLE ROW LEVEL SECURITY;
ALTER TABLE health_sleep ENABLE ROW LEVEL SECURITY;
ALTER TABLE health_weight_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE health_daily_summary ENABLE ROW LEVEL SECURITY;
ALTER TABLE gear ENABLE ROW LEVEL SECURITY;
ALTER TABLE segment_efforts ENABLE ROW LEVEL SECURITY;
ALTER TABLE pmc_daily ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_daily_features ENABLE ROW LEVEL SECURITY;
ALTER TABLE tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE planned_routes ENABLE ROW LEVEL SECURITY;
ALTER TABLE automation_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS sql_agent_isolation ON activities;
CREATE POLICY sql_agent_isolation ON activities FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON activity_photos;
CREATE POLICY sql_agent_isolation ON activity_photos FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON activity_gear_assignments;
CREATE POLICY sql_agent_isolation ON activity_gear_assignments FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON health_snapshots;
CREATE POLICY sql_agent_isolation ON health_snapshots FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON health_sleep;
CREATE POLICY sql_agent_isolation ON health_sleep FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON health_weight_entries;
CREATE POLICY sql_agent_isolation ON health_weight_entries FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON health_daily_summary;
CREATE POLICY sql_agent_isolation ON health_daily_summary FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON gear;
CREATE POLICY sql_agent_isolation ON gear FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON segment_efforts;
CREATE POLICY sql_agent_isolation ON segment_efforts FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON pmc_daily;
CREATE POLICY sql_agent_isolation ON pmc_daily FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON user_daily_features;
CREATE POLICY sql_agent_isolation ON user_daily_features FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON tags;
CREATE POLICY sql_agent_isolation ON tags FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON planned_routes;
CREATE POLICY sql_agent_isolation ON planned_routes FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON automation_rules;
CREATE POLICY sql_agent_isolation ON automation_rules FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
DROP POLICY IF EXISTS sql_agent_isolation ON devices;
CREATE POLICY sql_agent_isolation ON devices FOR SELECT TO skadia_sql_agent
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

-- 3b. Activity child tables (12)
GRANT SELECT ON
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
    activity_sensors
TO skadia_sql_agent;

ALTER TABLE activity_laps ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_splits ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_intervals ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_detected_laps ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_climbs ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_geo_tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_stops ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_rr_intervals ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_tags ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_weather ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_enrichments ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_sensors ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS sql_agent_isolation ON activity_laps;
CREATE POLICY sql_agent_isolation ON activity_laps FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_splits;
CREATE POLICY sql_agent_isolation ON activity_splits FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_intervals;
CREATE POLICY sql_agent_isolation ON activity_intervals FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_detected_laps;
CREATE POLICY sql_agent_isolation ON activity_detected_laps FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_climbs;
CREATE POLICY sql_agent_isolation ON activity_climbs FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_geo_tags;
CREATE POLICY sql_agent_isolation ON activity_geo_tags FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_stops;
CREATE POLICY sql_agent_isolation ON activity_stops FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_rr_intervals;
CREATE POLICY sql_agent_isolation ON activity_rr_intervals FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_tags;
CREATE POLICY sql_agent_isolation ON activity_tags FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_weather;
CREATE POLICY sql_agent_isolation ON activity_weather FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_enrichments;
CREATE POLICY sql_agent_isolation ON activity_enrichments FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON activity_sensors;
CREATE POLICY sql_agent_isolation ON activity_sensors FOR SELECT TO skadia_sql_agent
    USING (activity_id IN (SELECT id FROM public.activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));

-- 3c. Gear child tables (3)
GRANT SELECT ON
    gear_components,
    gear_service_events,
    gear_service_intervals
TO skadia_sql_agent;

ALTER TABLE gear_components ENABLE ROW LEVEL SECURITY;
ALTER TABLE gear_service_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE gear_service_intervals ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS sql_agent_isolation ON gear_components;
CREATE POLICY sql_agent_isolation ON gear_components FOR SELECT TO skadia_sql_agent
    USING (gear_id IN (SELECT id FROM public.gear WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
DROP POLICY IF EXISTS sql_agent_isolation ON gear_service_events;
CREATE POLICY sql_agent_isolation ON gear_service_events FOR SELECT TO skadia_sql_agent
    USING (component_id IN (
        SELECT gc.id FROM public.gear_components gc
        JOIN public.gear g ON g.id = gc.gear_id
        WHERE g.user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    ));
DROP POLICY IF EXISTS sql_agent_isolation ON gear_service_intervals;
CREATE POLICY sql_agent_isolation ON gear_service_intervals FOR SELECT TO skadia_sql_agent
    USING (component_id IN (
        SELECT gc.id FROM public.gear_components gc
        JOIN public.gear g ON g.id = gc.gear_id
        WHERE g.user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    ));

-- 4. Public OSM tables (7) — guarded with to_regclass in case OSM tables are rebuilt.
DO $$
DECLARE
    tbl TEXT;
BEGIN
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
            EXECUTE format('GRANT SELECT ON TABLE public.%I TO skadia_readonly, skadia_sql_agent', tbl);
        END IF;
    END LOOP;
END
$$;
