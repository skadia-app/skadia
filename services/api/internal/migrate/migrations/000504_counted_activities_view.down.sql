-- Columns cannot be removed with CREATE OR REPLACE, so the first view is
-- created again as before.
DROP VIEW public.skadia_counted_activities;
DROP VIEW public.skadia_activity_recordings;

CREATE VIEW public.skadia_activity_recordings
WITH (security_invoker = true) AS
SELECT a.id AS activity_id,
       a.user_id,
       COALESCE(parent.id, a.id) AS top_id,
       a.is_group_secondary OR COALESCE(parent.is_group_secondary, false) AS is_secondary
FROM public.activities a
LEFT JOIN public.activities parent ON parent.id = a.parent_id AND parent.user_id = a.user_id
WHERE NOT EXISTS (
    SELECT 1 FROM public.activities source
    JOIN public.activity_fusion_memberships fm
      ON fm.source_id = source.id AND fm.user_id = source.user_id
    JOIN public.activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
    WHERE source.user_id = a.user_id AND source.id IN (a.id, a.parent_id)
      AND (source.parent_id = fm.merged_id
           OR (source.parent_id IS NULL AND NOT (merged.is_group_secondary AND EXISTS (
               SELECT 1 FROM public.recording_group_members sm
               JOIN public.recording_group_members mm ON mm.group_id = sm.group_id
               WHERE sm.activity_id = source.id AND mm.activity_id = merged.id
           ))))
);

DO $grants$
DECLARE
    grantee record;
    reader name;
BEGIN
    -- Remove grants copied from the defaults of an installation.
    REVOKE ALL ON TABLE public.skadia_activity_recordings FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS acl
        JOIN pg_catalog.pg_roles AS r ON r.oid = acl.grantee
        WHERE c.oid = 'public.skadia_activity_recordings'::regclass AND acl.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_activity_recordings FROM %I CASCADE', grantee.rolname);
    END LOOP;
    FOREACH reader IN ARRAY ARRAY[public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_request')]
    LOOP
        EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_activity_recordings TO %I', reader);
    END LOOP;
END
$grants$;
