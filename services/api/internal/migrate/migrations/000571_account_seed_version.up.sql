-- Select accounts due for built-in rules and eligible for folder watchers.
UPDATE skadia_rules.purpose SET rights='SELECT (id,deleted_at,is_active,system_artifacts_version,hotfolder_enabled)'
WHERE task='upkeep' AND rel='users';

-- Storage checks exclude files whose account is already being purged.
UPDATE skadia_rules.purpose
SET rights=replace(rights,'pending_email,must_change_password)','pending_email,must_change_password,purge_started_at)')
WHERE task='admin' AND rel='users';

-- Match offline map probe results to registered workers.
INSERT INTO skadia_rules.purpose(task,rel,rights) VALUES ('maps','task_workers','SELECT (worker_id)');
