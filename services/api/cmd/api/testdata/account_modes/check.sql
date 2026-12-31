-- A check of the values that another worker holds.
INSERT INTO background_jobs (user_id, job_type, locked_by, lease_until, run_params)
VALUES ('$a$', 'value_check', 'synthetic', '2100-01-01', '{"dry_run": true}');
SELECT 'check', id FROM background_jobs WHERE locked_by = 'synthetic';
