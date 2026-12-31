-- A run of another worker that is still there.
INSERT INTO task_workers (worker_id, hostname, heartbeat_at, runs_tasks) VALUES ('synthetic', 'synthetic', '2100-01-01', false);
SELECT set_config('skadia.worker_id', 'synthetic', true);
INSERT INTO background_jobs (user_id, job_type, cancellable) VALUES ('$a$', 'synthetic', true);
SELECT 'going', id FROM background_jobs WHERE job_type = 'synthetic';
