DO $rollback$
DECLARE
    stream_owner CONSTANT name := public.skadia_db_role('skadia_stream');
    temporary_inherit boolean;
    existing_membership boolean;
BEGIN
    IF (SELECT count(*) FROM pg_catalog.pg_class AS c
        JOIN pg_catalog.pg_roles AS r ON r.oid = c.relowner
        WHERE c.oid IN ('public.skadia_activity_measurement_stream'::regclass,
                        'public.skadia_activity_measurement_fields'::regclass)
          AND r.rolname = stream_owner
          AND pg_catalog.shobj_description(r.oid, 'pg_authid') = 'Skadia database role for ' || current_database()) <> 2
    THEN
        RAISE EXCEPTION 'Cannot roll back activity measurement reads: projection owner does not match the installed role';
    END IF;

    temporary_inherit := NOT pg_catalog.pg_has_role(CURRENT_USER, stream_owner, 'USAGE');
    IF temporary_inherit THEN
        SELECT EXISTS (
            SELECT FROM pg_catalog.pg_auth_members
            WHERE roleid = stream_owner::regrole AND member = CURRENT_USER::regrole AND grantor = CURRENT_USER::regrole
        ) INTO existing_membership;
        IF existing_membership THEN
            EXECUTE pg_catalog.format('GRANT %I TO CURRENT_USER WITH INHERIT TRUE GRANTED BY CURRENT_USER', stream_owner);
        ELSE
            EXECUTE pg_catalog.format('GRANT %I TO CURRENT_USER WITH INHERIT TRUE, SET FALSE GRANTED BY CURRENT_USER', stream_owner);
        END IF;
    END IF;

    DROP VIEW public.skadia_activity_measurement_fields;
    DROP VIEW public.skadia_activity_measurement_stream;
    DROP VIEW public.skadia_activity_measurement_field_catalog;
    DROP VIEW public.skadia_activity_measurement_sources;
    DROP VIEW public.skadia_activity_recording_sources;

    IF temporary_inherit THEN
        IF existing_membership THEN
            EXECUTE pg_catalog.format('REVOKE INHERIT OPTION FOR %I FROM CURRENT_USER GRANTED BY CURRENT_USER', stream_owner);
        ELSE
            EXECUTE pg_catalog.format('REVOKE %I FROM CURRENT_USER GRANTED BY CURRENT_USER', stream_owner);
        END IF;
    END IF;
END
$rollback$;
