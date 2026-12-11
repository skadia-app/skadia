-- Down migration for activity_value_decisions.
--
-- DATA LOSS WARNING: drops all value decisions, device value rules and check
-- cache rows, and the lease state of running background jobs.

DROP INDEX IF EXISTS background_jobs_lease;
ALTER TABLE background_jobs DROP COLUMN IF EXISTS run_params;
ALTER TABLE background_jobs DROP COLUMN IF EXISTS lease_until;
ALTER TABLE background_jobs DROP COLUMN IF EXISTS locked_by;
ALTER TABLE background_jobs DROP COLUMN IF EXISTS cursor_activity_id;

DROP TABLE IF EXISTS activity_value_check_cache;
DROP FUNCTION IF EXISTS activity_value_check_cache_user_match();

DROP TABLE IF EXISTS device_value_rules;
DROP FUNCTION IF EXISTS device_value_rules_user_match();

DROP TABLE IF EXISTS activity_value_decisions;
DROP FUNCTION IF EXISTS activity_value_decisions_user_match();
