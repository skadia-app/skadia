-- Reverts the task engine schema. The one-time cleanup of rows left
-- 'running' by earlier processes is not reversible and is not undone.

DROP TRIGGER IF EXISTS background_jobs_stamp_worker ON background_jobs;
DROP TRIGGER IF EXISTS garmin_import_jobs_stamp_worker ON garmin_import_jobs;
DROP TRIGGER IF EXISTS strava_import_jobs_stamp_worker ON strava_import_jobs;
DROP FUNCTION IF EXISTS stamp_job_worker();

ALTER TABLE osm_import_regions DROP COLUMN IF EXISTS update_duration_s;

ALTER TABLE garmin_import_jobs
    DROP COLUMN IF EXISTS writer_addr,
    DROP COLUMN IF EXISTS writer_role,
    DROP COLUMN IF EXISTS worker_id;
ALTER TABLE strava_import_jobs
    DROP COLUMN IF EXISTS writer_addr,
    DROP COLUMN IF EXISTS writer_role,
    DROP COLUMN IF EXISTS worker_id;

DROP INDEX IF EXISTS background_jobs_worker;
DROP INDEX IF EXISTS background_jobs_runs_started;
DROP INDEX IF EXISTS background_jobs_task;

ALTER TABLE background_jobs
    DROP COLUMN IF EXISTS writer_addr,
    DROP COLUMN IF EXISTS writer_role,
    DROP COLUMN IF EXISTS cancel_requested_at,
    DROP COLUMN IF EXISTS cancellable,
    DROP COLUMN IF EXISTS worker_id,
    DROP COLUMN IF EXISTS resource_class,
    DROP COLUMN IF EXISTS attempt,
    DROP COLUMN IF EXISTS triggered_by,
    DROP COLUMN IF EXISTS schedule_id,
    DROP COLUMN IF EXISTS task_key;

-- The seeded built-in schedule goes with its table.
DELETE FROM task_schedules WHERE builtin_key = 'geodata.osm_update';
DROP TABLE IF EXISTS task_schedules;
DROP TABLE IF EXISTS task_workers;
