ALTER TABLE public.recording_group_members RESET (autovacuum_analyze_scale_factor);
ALTER TABLE public.recording_groups RESET (autovacuum_analyze_scale_factor);
ALTER TABLE public.activity_fusion_memberships RESET (autovacuum_analyze_scale_factor);

DROP VIEW public.skadia_outing_contributions;
-- Columns cannot be removed from a view in place.
DROP VIEW public.skadia_activity_contributions;
CREATE VIEW public.skadia_activity_contributions
WITH (security_invoker = true) AS
SELECT r.activity_id,
       r.user_id,
       NOT (r.excluded_places OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_places,
       NOT (r.excluded_segments OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_segments,
       COALESCE(main.id, r.activity_id) AS main_activity_id,
       r.top_id
FROM public.skadia_activity_recordings r
LEFT JOIN public.recording_group_members member ON member.activity_id = r.top_id
LEFT JOIN public.recording_groups grp ON grp.id = member.group_id
LEFT JOIN public.activities main ON main.id = grp.primary_activity_id AND main.user_id IS NOT DISTINCT FROM r.user_id
LEFT JOIN public.activities main_whole ON main_whole.id = main.parent_id AND main_whole.user_id IS NOT DISTINCT FROM r.user_id;

-- Only the read-only role had access.
DO $grants$
DECLARE
    grantee record;
BEGIN
    -- Remove grants copied from the defaults of an installation.
    REVOKE ALL ON TABLE public.skadia_activity_contributions FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS acl
        JOIN pg_catalog.pg_roles AS r ON r.oid = acl.grantee
        WHERE c.oid = 'public.skadia_activity_contributions'::regclass AND acl.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_activity_contributions FROM %I CASCADE', grantee.rolname);
    END LOOP;
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_activity_contributions TO %I', public.skadia_db_role('skadia_readonly'));
END
$grants$;
