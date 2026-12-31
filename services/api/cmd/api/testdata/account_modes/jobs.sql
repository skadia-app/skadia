-- A job of an account that failed and the archive of another job, so that the
-- system status has something to count that is not of the administrator, and a
-- job of the installation for the job list.
INSERT INTO background_jobs (user_id, job_type, entity_name, status, finished_at)
VALUES ('system', 'synthetic_system', 'synthetic system job', 'completed', now());
INSERT INTO background_jobs (user_id, job_type, entity_name, status, error, finished_at)
VALUES ('$a$', 'synthetic', 'synthetic job', 'failed', 'synthetic', now());
WITH export AS (
	INSERT INTO background_jobs (user_id, job_type, entity_name, status, finished_at)
	VALUES ('$b$', 'gdpr_export', 'synthetic archive', 'completed', now()) RETURNING id
)
INSERT INTO gdpr_artifact_reservations (job_id, user_id, backend, kind, reserved_bytes, committed_bytes, expires_at)
SELECT id, '$b$', 'local', 'export', 5000, 4242, '2100-01-01' FROM export;
SELECT 'failed', id FROM background_jobs WHERE error = 'synthetic';
