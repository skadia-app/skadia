UPDATE skadia_rules.purpose SET rights='SELECT (worker_id)'
WHERE task='maps' AND rel='task_workers';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='task_workers';
