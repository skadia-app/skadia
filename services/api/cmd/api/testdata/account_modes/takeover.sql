-- An account of an older version, and the job that its server starts for it.
DELETE FROM workshop_accounts WHERE user_id = '$a$';
INSERT INTO workshop_takeover_checks (user_id, outcome) VALUES ('$a$', 'pending') ON CONFLICT (user_id) DO UPDATE SET outcome = 'pending';
INSERT INTO background_jobs (user_id, job_type, status, run_params) VALUES ('$a$', 'workshop_takeover', 'running', '{"user_id":"$a$"}');
SELECT 'takeover', 'due';
