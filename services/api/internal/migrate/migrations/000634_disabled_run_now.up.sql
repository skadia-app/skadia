-- Only a direct run-now on a disabled schedule sets this timestamp. In
-- particular, old due times and rule requests never become runnable.
ALTER TABLE task_schedules ADD COLUMN disabled_run_requested_at timestamptz;
CREATE INDEX task_schedules_disabled_requests ON task_schedules (disabled_run_requested_at)
    WHERE NOT enabled AND NOT retired AND disabled_run_requested_at IS NOT NULL;

-- Older processes ignore the new column when claiming and completing jobs.
-- Convert a waiting click on enable even when an older process does the
-- enabling. Schedule writers hold the row lock before changing the run.
CREATE FUNCTION task_schedule_enable_request() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    -- A change to a one-off date must not inherit a request for the
    -- previous recurring schedule, including edits by older processes.
    IF NEW.kind = 'once' AND OLD.kind <> 'once' AND OLD.disabled_run_requested_at IS NOT NULL THEN
        NEW.disabled_run_requested_at := NULL;
        NEW.requested_by := NULL;
        RETURN NEW;
    END IF;
    IF NEW.last_error = 'owner_not_permitted' THEN
        NEW.last_error := NULL;
    END IF;
    IF OLD.disabled_run_requested_at IS NULL THEN
        RETURN NEW;
    END IF;
    NEW.disabled_run_requested_at := NULL;
    IF NOT NEW.retired AND NEW.kind <> 'event' THEN
        NEW.ignore_window_once := true;
        NEW.rerun_requested := EXISTS (
            SELECT 1 FROM public.background_jobs WHERE schedule_id = NEW.id AND status = 'running'
        );
        IF NEW.rerun_requested THEN
            NEW.next_run_at := NULL;
            NEW.next_trigger := NULL;
        ELSE
            NEW.next_run_at := OLD.disabled_run_requested_at;
            NEW.next_trigger := 'manual';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER task_schedule_enable_request
BEFORE UPDATE OF enabled, kind ON task_schedules
FOR EACH ROW WHEN (NOT OLD.enabled AND
    (NEW.enabled OR (OLD.disabled_run_requested_at IS NOT NULL AND NEW.kind = 'once' AND OLD.kind <> 'once')))
EXECUTE FUNCTION task_schedule_enable_request();
