DO $rollback$
DECLARE
    stream_owner name := public.skadia_db_role('skadia_stream');
BEGIN
    -- Only remove the role that owns the installed projection in this database.
    IF NOT EXISTS (
        SELECT FROM pg_catalog.pg_class AS c
        JOIN pg_catalog.pg_roles AS r ON r.oid = c.relowner
        WHERE c.oid = 'public.skadia_activity_detail_stream'::regclass
          AND r.rolname = stream_owner
          AND pg_catalog.shobj_description(r.oid, 'pg_authid') = 'Skadia database role for ' || current_database()
    ) THEN
        RAISE EXCEPTION 'Cannot roll back activity detail stream: projection owner does not match the installed role';
    END IF;

    -- Permit a non-superuser migration role to drop the owned view without
    -- leaving a membership grant; dropping the role removes the grant below.
    IF NOT (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
        EXECUTE pg_catalog.format('GRANT %I TO CURRENT_USER WITH INHERIT TRUE, SET FALSE GRANTED BY CURRENT_USER', stream_owner);
    END IF;
    DROP VIEW public.skadia_activity_detail_stream;
    DROP VIEW public.skadia_activity_detail_parent;
    EXECUTE pg_catalog.format('REVOKE SELECT ON TABLE public.activity_streams FROM %I', stream_owner);
    EXECUTE pg_catalog.format('REVOKE USAGE ON SCHEMA public FROM %I', stream_owner);
    EXECUTE pg_catalog.format('DROP ROLE %I', stream_owner);
END
$rollback$;
