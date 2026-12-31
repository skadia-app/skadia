-- A run that a server left behind when it stopped.
INSERT INTO background_jobs (user_id, job_type, entity_name, status, task_key, cancellable, locked_by)
VALUES ('$b$', 'synthetic', 'synthetic run', 'running', 'synthetic', true, 'synthetic') RETURNING 'run', id;
