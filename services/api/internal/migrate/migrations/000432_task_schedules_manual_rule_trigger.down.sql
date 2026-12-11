-- Reverts the manual schedule kind and the rule request marker. Manual
-- schedules have no timing an older version could run them by; they are
-- deleted (their runs stay in the history with schedule_id NULL).

DELETE FROM task_schedules WHERE kind = 'manual';

ALTER TABLE task_schedules DROP CONSTRAINT IF EXISTS task_schedules_manual_no_timing;
ALTER TABLE task_schedules DROP CONSTRAINT task_schedules_kind_check;
ALTER TABLE task_schedules ADD CONSTRAINT task_schedules_kind_check
    CHECK (kind IN ('interval', 'calendar', 'once', 'event'));

ALTER TABLE task_schedules DROP COLUMN IF EXISTS last_rule_triggered_at;
