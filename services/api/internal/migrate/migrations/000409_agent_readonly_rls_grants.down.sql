-- Revert grants and RLS policies added by agent_readonly_rls_grants.
-- Note: pre-existing grants on analytics_cache (000126), osm_routes (000152),
-- osm_pois and osm_ways (000370) are preserved; only the newly added policies
-- and grants are reverted.

DROP POLICY IF EXISTS user_isolation_via_component ON gear_service_intervals;
DROP POLICY IF EXISTS user_isolation_via_component ON gear_service_events;
ALTER TABLE gear_service_intervals DISABLE ROW LEVEL SECURITY;
ALTER TABLE gear_service_events DISABLE ROW LEVEL SECURITY;
REVOKE SELECT ON gear_service_events, gear_service_intervals FROM skadia_readonly;

DROP POLICY IF EXISTS user_isolation_via_activity ON activity_weather;
DROP POLICY IF EXISTS user_isolation_via_activity ON activity_sensors;
DROP POLICY IF EXISTS user_isolation_via_activity ON activity_enrichments;
DROP POLICY IF EXISTS user_isolation_via_activity ON activity_enrichment_meta;
DROP POLICY IF EXISTS user_isolation_via_activity ON activity_detected_laps;
DROP POLICY IF EXISTS user_isolation_via_activity ON activity_climbs;
ALTER TABLE activity_weather DISABLE ROW LEVEL SECURITY;
ALTER TABLE activity_sensors DISABLE ROW LEVEL SECURITY;
ALTER TABLE activity_enrichments DISABLE ROW LEVEL SECURITY;
ALTER TABLE activity_enrichment_meta DISABLE ROW LEVEL SECURITY;
ALTER TABLE activity_detected_laps DISABLE ROW LEVEL SECURITY;
ALTER TABLE activity_climbs DISABLE ROW LEVEL SECURITY;
REVOKE SELECT ON
    activity_climbs,
    activity_detected_laps,
    activity_enrichment_meta,
    activity_enrichments,
    activity_sensors,
    activity_weather
FROM skadia_readonly;

DROP POLICY IF EXISTS user_isolation_direct ON planned_routes;
DROP POLICY IF EXISTS user_isolation_direct ON health_daily_summary;
DROP POLICY IF EXISTS user_isolation_direct ON gear_documents;
DROP POLICY IF EXISTS user_isolation_direct ON devices;
DROP POLICY IF EXISTS user_isolation_direct ON background_jobs;
DROP POLICY IF EXISTS user_isolation_direct ON analytics_cache;
ALTER TABLE planned_routes DISABLE ROW LEVEL SECURITY;
ALTER TABLE health_daily_summary DISABLE ROW LEVEL SECURITY;
ALTER TABLE gear_documents DISABLE ROW LEVEL SECURITY;
ALTER TABLE devices DISABLE ROW LEVEL SECURITY;
ALTER TABLE background_jobs DISABLE ROW LEVEL SECURITY;
ALTER TABLE analytics_cache DISABLE ROW LEVEL SECURITY;
REVOKE SELECT ON
    background_jobs,
    devices,
    gear_documents,
    health_daily_summary,
    planned_routes
FROM skadia_readonly;
