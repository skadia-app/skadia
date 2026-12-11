-- Schedules of user tasks: the marker of a run started directly by its owner
-- and read access for the read-only role, limited to the reader's own user
-- schedules.

ALTER TABLE task_schedules ADD COLUMN interactive boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN task_schedules.interactive IS
    'once schedule that carries one run started directly by its owner; hidden from schedule lists, exempt from the per-user limits';

-- The read-only role sees the user schedules of the user named in
-- app.current_user_id and never a system schedule. The API pool connects as
-- the table owner, so row level security is not forced on it.
ALTER TABLE task_schedules ENABLE ROW LEVEL SECURITY;

DO $readonly_grant$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'skadia_readonly') THEN
        GRANT SELECT ON task_schedules TO skadia_readonly;
        DROP POLICY IF EXISTS user_isolation_direct ON task_schedules;
        CREATE POLICY user_isolation_direct ON task_schedules FOR SELECT TO skadia_readonly
            USING (scope = 'user'
                   AND user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
    END IF;
END;
$readonly_grant$;
