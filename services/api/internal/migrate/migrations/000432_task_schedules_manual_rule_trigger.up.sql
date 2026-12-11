-- Schedules without a timing of their own (kind 'manual'): their next_run_at
-- is set only by a request, from the owner's run-now or from a rule action
-- that starts the schedule. last_rule_triggered_at is the hourly marker of
-- such rule requests; it keeps a rule run over many activities from issuing
-- one request per activity.

ALTER TABLE task_schedules ADD COLUMN last_rule_triggered_at timestamptz;
COMMENT ON COLUMN task_schedules.last_rule_triggered_at IS
    'time of the last run request made by a rule action; at most one such request per schedule and hour';

ALTER TABLE task_schedules DROP CONSTRAINT task_schedules_kind_check;
ALTER TABLE task_schedules ADD CONSTRAINT task_schedules_kind_check
    CHECK (kind IN ('interval', 'calendar', 'once', 'event', 'manual'));

-- A manual schedule has no timing columns.
ALTER TABLE task_schedules ADD CONSTRAINT task_schedules_manual_no_timing CHECK (
    kind <> 'manual' OR (interval_seconds IS NULL AND cal_frequency IS NULL AND cal_every = 1
                         AND cal_anchor IS NULL AND cal_weekday IS NULL AND cal_day IS NULL
                         AND cal_time IS NULL AND timezone IS NULL AND run_at IS NULL
                         AND event_key IS NULL));
