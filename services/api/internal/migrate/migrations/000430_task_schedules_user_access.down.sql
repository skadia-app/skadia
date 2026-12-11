-- Reverts the read access of the read-only role and the interactive marker.

DROP POLICY IF EXISTS user_isolation_direct ON task_schedules;
ALTER TABLE task_schedules DISABLE ROW LEVEL SECURITY;

DO $readonly_revoke$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        REVOKE ALL ON task_schedules FROM skadia_readonly;
    END IF;
END;
$readonly_revoke$;

ALTER TABLE task_schedules DROP COLUMN IF EXISTS interactive;
