-- Inspect sessions as the installer. Only the login that stamped a row
-- can establish that its unstamped writer has left this database.
CREATE FUNCTION public.skadia_writer_gone(writer_role text, writer_addr inet) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT writer_role = session_user::text AND NOT EXISTS (
        SELECT FROM pg_stat_activity a
        WHERE a.datname = current_database() AND a.backend_type = 'client backend'
          AND a.usename = session_user
          AND a.client_addr IS NOT DISTINCT FROM writer_addr
          AND NOT starts_with(coalesce(a.application_name, ''), 'skadia-api:'))
$$;

-- Only registered peers of this worker, after at least the normal lease.
-- The caller supplies neither a target worker nor a backend identifier.
CREATE FUNCTION public.skadia_reap_worker_sessions(lease_seconds double precision) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT pg_terminate_backend(a.pid)
    FROM pg_stat_activity a
    JOIN public.task_workers w ON a.application_name = 'skadia-api:' || w.worker_id
    WHERE a.datname = current_database() AND a.backend_type = 'client backend'
      AND a.usename = session_user AND a.pid <> pg_backend_pid()
      AND w.worker_id <> nullif(current_setting('skadia.worker_id', true), '')
      AND w.heartbeat_at <= now() - make_interval(secs => greatest(lease_seconds, 90))
$$;

REVOKE ALL ON FUNCTION public.skadia_writer_gone(text,inet), public.skadia_reap_worker_sessions(double precision) FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES
    ('public.skadia_writer_gone(text,inet)', '{jobs}'),
    ('public.skadia_reap_worker_sessions(double precision)', '{jobs}');
