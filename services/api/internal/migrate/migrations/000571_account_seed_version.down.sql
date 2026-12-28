UPDATE skadia_rules.purpose SET rights='SELECT (id,deleted_at,is_active)'
WHERE task='upkeep' AND rel='users';
UPDATE skadia_rules.purpose
SET rights=replace(rights,'pending_email,must_change_password,purge_started_at)','pending_email,must_change_password)')
WHERE task='admin' AND rel='users';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='users';

DELETE FROM skadia_rules.purpose WHERE task='maps' AND rel='task_workers';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='task_workers';
