-- The logins the server processes of this installation work with. The
-- functions that look for the sessions of a server process take them from
-- here: the owner, who set the installation up and whose rights this
-- function has, and the login of the calling session, for a server that
-- works with another one.
CREATE FUNCTION public.skadia_server_logins() RETURNS SETOF text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT current_user::text UNION SELECT session_user::text
$$;

-- Active statements of one server process, named by the application name of
-- its sessions, that run longer than older_than. A name longer than a session
-- can carry matches none: cut off, it could be the name of another process.
CREATE FUNCTION public.skadia_cancel_worker_queries(application_name text, older_than interval) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT pg_cancel_backend(a.pid)
    FROM pg_stat_activity a
    WHERE a.datname = current_database()
      AND a.application_name = skadia_cancel_worker_queries.application_name
      AND a.usename IN (SELECT public.skadia_server_logins())
      AND a.pid <> pg_backend_pid() AND a.state = 'active'
      AND a.query_start < now() - older_than
$$;

CREATE OR REPLACE FUNCTION public.skadia_reap_worker_sessions(lease_seconds double precision) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT pg_terminate_backend(a.pid)
    FROM pg_stat_activity a
    JOIN public.task_workers w ON a.application_name = 'skadia-api:' || w.worker_id
    WHERE a.datname = current_database() AND a.backend_type = 'client backend'
      AND a.usename IN (SELECT public.skadia_server_logins()) AND a.pid <> pg_backend_pid()
      AND w.worker_id <> nullif(current_setting('skadia.worker_id', true), '')
      AND w.heartbeat_at <= now() - make_interval(secs => greatest(lease_seconds, 90))
$$;

REVOKE ALL ON FUNCTION public.skadia_server_logins(), public.skadia_cancel_worker_queries(text,interval) FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES
    ('public.skadia_server_logins()', '{}'),
    ('public.skadia_cancel_worker_queries(text,interval)', '{jobs}');
