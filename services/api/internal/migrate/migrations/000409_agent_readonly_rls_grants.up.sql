-- Grant SELECT + Row-Level Security isolation to skadia_readonly for all tables
-- read by agent read/preview tools so read tools can run strictly through
-- ReadonlyPool with SET LOCAL app.current_user_id instead of bypassing RLS on
-- the owner pool.

-- 1. Direct user_id tables
GRANT SELECT ON
    analytics_cache,
    background_jobs,
    devices,
    gear_documents,
    health_daily_summary,
    planned_routes
TO skadia_readonly;

ALTER TABLE analytics_cache ENABLE ROW LEVEL SECURITY;
ALTER TABLE background_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE gear_documents ENABLE ROW LEVEL SECURITY;
ALTER TABLE health_daily_summary ENABLE ROW LEVEL SECURITY;
ALTER TABLE planned_routes ENABLE ROW LEVEL SECURITY;

CREATE POLICY user_isolation_direct ON analytics_cache FOR SELECT TO skadia_readonly
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
CREATE POLICY user_isolation_direct ON background_jobs FOR SELECT TO skadia_readonly
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), ''));
CREATE POLICY user_isolation_direct ON devices FOR SELECT TO skadia_readonly
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
CREATE POLICY user_isolation_direct ON gear_documents FOR SELECT TO skadia_readonly
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
CREATE POLICY user_isolation_direct ON health_daily_summary FOR SELECT TO skadia_readonly
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
CREATE POLICY user_isolation_direct ON planned_routes FOR SELECT TO skadia_readonly
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

-- 2. Activity child tables (isolated via activities.user_id)
GRANT SELECT ON
    activity_climbs,
    activity_detected_laps,
    activity_enrichment_meta,
    activity_enrichments,
    activity_sensors,
    activity_weather
TO skadia_readonly;

ALTER TABLE activity_climbs ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_detected_laps ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_enrichment_meta ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_enrichments ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_sensors ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_weather ENABLE ROW LEVEL SECURITY;

CREATE POLICY user_isolation_via_activity ON activity_climbs FOR SELECT TO skadia_readonly
    USING (activity_id IN (SELECT id FROM activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
CREATE POLICY user_isolation_via_activity ON activity_detected_laps FOR SELECT TO skadia_readonly
    USING (activity_id IN (SELECT id FROM activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
CREATE POLICY user_isolation_via_activity ON activity_enrichment_meta FOR SELECT TO skadia_readonly
    USING (activity_id IN (SELECT id FROM activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
CREATE POLICY user_isolation_via_activity ON activity_enrichments FOR SELECT TO skadia_readonly
    USING (activity_id IN (SELECT id FROM activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
CREATE POLICY user_isolation_via_activity ON activity_sensors FOR SELECT TO skadia_readonly
    USING (activity_id IN (SELECT id FROM activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));
CREATE POLICY user_isolation_via_activity ON activity_weather FOR SELECT TO skadia_readonly
    USING (activity_id IN (SELECT id FROM activities WHERE user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid));

-- 3. Gear component child tables (isolated via gear_components -> gear.user_id)
GRANT SELECT ON
    gear_service_events,
    gear_service_intervals
TO skadia_readonly;

ALTER TABLE gear_service_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE gear_service_intervals ENABLE ROW LEVEL SECURITY;

CREATE POLICY user_isolation_via_component ON gear_service_events FOR SELECT TO skadia_readonly
    USING (component_id IN (
        SELECT gc.id FROM gear_components gc
        JOIN gear g ON g.id = gc.gear_id
        WHERE g.user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    ));
CREATE POLICY user_isolation_via_component ON gear_service_intervals FOR SELECT TO skadia_readonly
    USING (component_id IN (
        SELECT gc.id FROM gear_components gc
        JOIN gear g ON g.id = gc.gear_id
        WHERE g.user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    ));

-- 4. Shared public OSM read-only tables (no user_id / no RLS).
-- Re-asserts SELECT on osm_pois/osm_ways/osm_routes (originally granted in
-- 000152/000370) in case an OSM region table rebuild dropped grants.
GRANT SELECT ON osm_pois, osm_ways, osm_routes TO skadia_readonly;
