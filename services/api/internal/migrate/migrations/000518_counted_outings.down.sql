-- Columns cannot be removed from a view in place.
DROP VIEW public.skadia_counted_activities;

CREATE VIEW public.skadia_counted_activities
WITH (security_invoker = true) AS
SELECT r.activity_id,
       r.user_id,
       NOT r.excluded_totals AS in_totals,
       NOT r.excluded_load AS in_load,
       NOT r.excluded_records AS in_records,
       NOT r.excluded_segments AS in_segments,
       NOT r.excluded_places AS in_places,
       NOT r.excluded_heatmap AS in_heatmap,
       NOT r.excluded_gear AS in_gear
FROM public.skadia_activity_recordings r
WHERE NOT r.is_secondary;

DO $grants$
DECLARE
    grantee record;
    reader name;
BEGIN
    -- Remove grants copied from the defaults of an installation.
    REVOKE ALL ON TABLE public.skadia_counted_activities FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS acl
        JOIN pg_catalog.pg_roles AS r ON r.oid = acl.grantee
        WHERE c.oid = 'public.skadia_counted_activities'::regclass AND acl.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_counted_activities FROM %I CASCADE', grantee.rolname);
    END LOOP;
    FOREACH reader IN ARRAY ARRAY[public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_request')]
    LOOP
        EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_counted_activities TO %I', reader);
    END LOOP;
END
$grants$;
