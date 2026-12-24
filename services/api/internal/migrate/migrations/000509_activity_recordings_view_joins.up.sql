-- skadia_activity_recordings compared every activity of a user with every source
-- of a fused activity, because one condition covered the activity and its
-- multisport activity. It now looks up the merges of each activity by its id.
-- The rows, the columns and the privileges stay the same.
--
-- Without statistics about an account the planner expects a single activity and
-- may read all of them for each one. Two changes keep that away:
--   * The accounts are compared with IS NOT DISTINCT FROM. It means the same for
--     columns that are never NULL, but no index serves it, so the lookup by id
--     is left. This does not help the request role, whose row policy compares
--     the account as well.
--   * The table is analyzed after a few hundred changes. By default a tenth of
--     all rows has to change, so on a large installation the activities of a
--     new account stayed unknown for a long time.
ALTER TABLE public.activities SET (autovacuum_analyze_scale_factor = 0.002, autovacuum_analyze_threshold = 200);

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
LEFT JOIN public.activities parent ON parent.id = a.parent_id AND parent.user_id IS NOT DISTINCT FROM a.user_id
CROSS JOIN LATERAL (
    SELECT bool_or(part.parent_id = fm.merged_id
                   OR (part.parent_id IS NULL AND NOT (merged.is_group_secondary AND EXISTS (
                       SELECT 1 FROM public.recording_group_members sm
                       JOIN public.recording_group_members mm ON mm.group_id = sm.group_id
                       WHERE sm.activity_id = part.id AND mm.activity_id = merged.id
                   )))) AS hidden
    FROM (VALUES (a.id, a.parent_id), (parent.id, parent.parent_id)) AS part(id, parent_id)
    JOIN public.activity_fusion_memberships fm ON fm.source_id = part.id AND fm.user_id IS NOT DISTINCT FROM a.user_id
    JOIN public.activities merged ON merged.id = fm.merged_id AND merged.user_id IS NOT DISTINCT FROM a.user_id
) merge
WHERE merge.hidden IS NOT TRUE;
