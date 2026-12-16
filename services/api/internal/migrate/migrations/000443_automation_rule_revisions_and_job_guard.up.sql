ALTER TABLE automation_rules
    ADD COLUMN IF NOT EXISTS version integer NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();

-- FORCE ROW LEVEL SECURITY also applies to a non-privileged table owner.
DO $$
DECLARE
    previous_uid text := COALESCE(current_setting('app.current_user_id', true), '');
    uid uuid;
BEGIN
    FOR uid IN SELECT id FROM users ORDER BY id LOOP
        PERFORM set_config('app.current_user_id', uid::text, true);
        UPDATE automation_rules
           SET updated_at = COALESCE(created_at, now())
         WHERE user_id = uid;
    END LOOP;
    PERFORM set_config('app.current_user_id', previous_uid, true);
END $$;

-- Keep writers out between reconciling old pairs and creating the index.
-- An older server may still own a job during a rolling upgrade. Follow the
-- task reaper's heartbeat lease and unstamped-writer checks, ignoring this
-- migration's own connection.
LOCK TABLE background_jobs IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
    WITH candidates AS (
        SELECT j.id, j.user_id, j.started_at,
               j.run_params IS NOT NULL OR CASE
                   WHEN j.worker_id IS NOT NULL THEN
                       COALESCE(w.heartbeat_at > now() - interval '90 seconds', false)
                   WHEN j.writer_role IS NULL THEN false
                   ELSE j.writer_role <> session_user::text OR EXISTS (
                       SELECT 1 FROM pg_stat_activity a
                        WHERE a.datname = current_database() AND a.pid <> pg_backend_pid()
                          AND a.backend_type = 'client backend' AND a.usename::text = j.writer_role
                          AND a.client_addr IS NOT DISTINCT FROM j.writer_addr
                          AND NOT starts_with(COALESCE(a.application_name, ''), 'skadia-api:')
                   )
               END AS live
          FROM background_jobs j
          LEFT JOIN task_workers w ON w.worker_id = j.worker_id
         WHERE j.status = 'running' AND j.job_type IN ('apply_rules', 'rule_apply')
    ), ranked AS (
        SELECT id, live, row_number() OVER (
            PARTITION BY user_id ORDER BY live DESC, started_at DESC, id DESC
        ) AS position
        FROM candidates
    )
    UPDATE background_jobs j
       SET status = 'failed', error = 'interrupted', finished_at = now()
      FROM ranked r
     WHERE j.id = r.id AND r.position > 1 AND NOT r.live;

    IF EXISTS (
        SELECT 1 FROM background_jobs
         WHERE status = 'running' AND job_type IN ('apply_rules', 'rule_apply')
         GROUP BY user_id HAVING count(*) > 1
    ) THEN
        RAISE EXCEPTION 'Concurrent rule applications are still active. Let them finish before retrying the migration.';
    END IF;
END $$;

CREATE UNIQUE INDEX IF NOT EXISTS idx_bg_jobs_one_running_rule_apply
    ON background_jobs (user_id)
    WHERE status = 'running' AND job_type IN ('apply_rules', 'rule_apply');

ALTER TABLE recording_group_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE activity_fusion_memberships ENABLE ROW LEVEL SECURITY;

DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE format('GRANT SELECT ON recording_group_members, activity_fusion_memberships TO %I', reader);
    EXECUTE format($policy$
        CREATE POLICY user_isolation_via_activity ON recording_group_members FOR SELECT TO %I
        USING (EXISTS (
            SELECT 1 FROM activities a
             WHERE a.id = activity_id
               AND a.user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
        ))
    $policy$, reader);
    EXECUTE format($policy$
        CREATE POLICY user_isolation_direct ON activity_fusion_memberships FOR SELECT TO %I
        USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
    $policy$, reader);
END $$;
