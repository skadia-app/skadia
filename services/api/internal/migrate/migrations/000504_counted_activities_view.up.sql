-- Which activities count where. skadia_activity_recordings now also says, per
-- area, whether a recording is left out by itself or by its multisport
-- activity; skadia_counted_activities has one row per recording that is not a
-- secondary, and in_<area> is true if it counts there. Statistics read the
-- second view, so that a new area or rule changes only the views.
--
-- All areas but two still follow exclude_from_stats. The heatmap has its own
-- flag, and gear cannot be left out yet. A virtual activity is always left out
-- of the heatmap; a multisport activity that is virtual hands nothing on, since
-- each of its virtual legs is left out by itself.
--
-- The privileges of the first view stay as they are: replacing a view keeps
-- them, and new columns are part of a grant on the whole view.
CREATE OR REPLACE VIEW public.skadia_activity_recordings
WITH (security_invoker = true) AS
SELECT a.id AS activity_id,
       a.user_id,
       COALESCE(parent.id, a.id) AS top_id,
       a.is_group_secondary OR COALESCE(parent.is_group_secondary, false) AS is_secondary,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_totals,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_load,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_records,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_segments,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_places,
       a.exclude_from_heatmap OR COALESCE(parent.exclude_from_heatmap AND NOT parent.is_virtual, false) AS excluded_heatmap,
       false AS excluded_gear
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
