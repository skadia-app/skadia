UPDATE skadia_rules.purpose SET rights='SELECT (worker_id,heartbeat_at,runs_tasks,volumes)'
WHERE task='maps' AND rel='task_workers';
