CREATE OR REPLACE FUNCTION public.skadia_reap_worker_sessions(lease_seconds double precision) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT pg_terminate_backend(a.pid)
    FROM pg_stat_activity a
    JOIN public.task_workers w ON a.application_name = 'skadia-api:' || w.worker_id
    WHERE a.datname = current_database() AND a.backend_type = 'client backend'
      AND a.usename = session_user AND a.pid <> pg_backend_pid()
      AND w.worker_id <> nullif(current_setting('skadia.worker_id', true), '')
      AND w.heartbeat_at <= now() - make_interval(secs => greatest(lease_seconds, 90))
$$;
DELETE FROM skadia_rules.routine WHERE signature IN (
    'public.skadia_server_logins()', 'public.skadia_cancel_worker_queries(text,interval)');
DROP FUNCTION public.skadia_cancel_worker_queries(text,interval), public.skadia_server_logins();
