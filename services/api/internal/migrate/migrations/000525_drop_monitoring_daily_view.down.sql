-- Versions that read health_monitoring_daily create it on startup, since a
-- continuous aggregate cannot be created in the transaction of a migration.
-- If such a version ran without this step, the next upgrade does not remove the
-- view again. It then has to be dropped by hand, as in the up migration.
SELECT 1;
