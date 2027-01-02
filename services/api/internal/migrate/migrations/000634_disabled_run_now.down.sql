DROP TRIGGER task_schedule_enable_request ON task_schedules;
DROP FUNCTION task_schedule_enable_request();
ALTER TABLE task_schedules DROP COLUMN disabled_run_requested_at;
