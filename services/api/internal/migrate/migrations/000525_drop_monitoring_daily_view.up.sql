-- The view held health values per UTC day and only for the days it was
-- refreshed for. They are now computed from health_monitoring_samples. The
-- view contains nothing but derived values.
DROP MATERIALIZED VIEW IF EXISTS health_monitoring_daily;
