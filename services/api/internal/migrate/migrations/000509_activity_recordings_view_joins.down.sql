ALTER TABLE public.activities RESET (autovacuum_analyze_scale_factor, autovacuum_analyze_threshold);

-- The previous form of the view with the same rows.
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
