-- The migration owner reads the private profile columns. The nested source
-- view still checks activity visibility as the Request role. No caller gains
-- a grant on users or a profile selector independent of the bound activity.
CREATE VIEW public.skadia_activity_zone_profile
WITH (security_invoker = false, security_barrier = true) AS
SELECT u.max_hr_bpm, u.max_hr_detected_bpm,
       -- Convert PostgreSQL's BC numbering to Go's year numbering.
       EXTRACT(YEAR FROM u.birth_date)::int +
           CASE WHEN u.birth_date < DATE '0001-01-01' THEN 1 ELSE 0 END AS birth_year
FROM public.users AS u
WHERE CURRENT_USER = public.skadia_db_role('skadia_request')
  AND u.id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
  AND pg_catalog.current_setting('skadia.activity_measurement_mode', true) = 'self'
  AND EXISTS (SELECT FROM public.skadia_activity_measurement_sources);

DO $install$
DECLARE
    profile CONSTANT regclass := 'public.skadia_activity_zone_profile'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    grantee name;
BEGIN
    IF NOT EXISTS (
        SELECT FROM pg_catalog.pg_roles WHERE rolname = request_role
          AND NOT (rolcanlogin OR rolsuper OR rolbypassrls)
    ) OR pg_catalog.has_any_column_privilege(request_role, 'public.users', 'SELECT') THEN
        RAISE EXCEPTION 'Cannot install activity zone profile: request role has incompatible rights'
            USING ERRCODE = '0A000';
    END IF;

    REVOKE ALL ON TABLE public.skadia_activity_zone_profile FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS a
        JOIN pg_catalog.pg_roles AS r ON r.oid = a.grantee
        WHERE c.oid = profile AND a.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_activity_zone_profile FROM %I CASCADE', grantee);
    END LOOP;
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_activity_zone_profile TO %I', request_role);
END
$install$;
