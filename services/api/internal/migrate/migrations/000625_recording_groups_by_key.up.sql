-- Same rows as before. Under row level security a join on COALESCE cannot use
-- an index, because PostgreSQL does not take it for free of side effects. It
-- then checked the access to every member of every group for each recording.
-- CASE gives the same value and is taken for safe.
SET LOCAL lock_timeout = '3s';

CREATE OR REPLACE VIEW public.skadia_activity_recordings WITH (security_invoker = true) AS
SELECT a.id AS activity_id,
    a.user_id,
    CASE WHEN parent.id IS NOT NULL THEN parent.id ELSE a.id END AS top_id,
    a.is_group_secondary OR COALESCE(parent.is_group_secondary, false) AS is_secondary,
    a.exclude_from_totals OR COALESCE(parent.exclude_from_totals, false) AS excluded_totals,
    a.exclude_from_load OR COALESCE(parent.exclude_from_load, false) AS excluded_load,
    a.exclude_from_records OR COALESCE(parent.exclude_from_records, false) AS excluded_records,
    a.exclude_from_segments OR COALESCE(parent.exclude_from_segments, false) AS excluded_segments,
    a.exclude_from_places OR COALESCE(parent.exclude_from_places, false) AS excluded_places,
    a.exclude_from_heatmap OR COALESCE(parent.exclude_from_heatmap AND NOT parent.is_virtual, false) AS excluded_heatmap,
    a.exclude_from_gear OR COALESCE(parent.exclude_from_gear, false) AS excluded_gear
   FROM activities a
     LEFT JOIN activities parent ON parent.id = a.parent_id AND NOT parent.user_id IS DISTINCT FROM a.user_id
     CROSS JOIN LATERAL ( SELECT bool_or(part.parent_id = fm.merged_id OR part.parent_id IS NULL AND NOT (merged.is_group_secondary AND (EXISTS ( SELECT 1
                   FROM recording_group_members sm
                     JOIN recording_group_members mm ON mm.group_id = sm.group_id
                  WHERE sm.activity_id = part.id AND mm.activity_id = merged.id)))) AS hidden
           FROM ( VALUES (a.id,a.parent_id), (parent.id,parent.parent_id)) part(id, parent_id)
             JOIN activity_fusion_memberships fm ON fm.source_id = part.id AND NOT fm.user_id IS DISTINCT FROM a.user_id
             JOIN activities merged ON merged.id = fm.merged_id AND NOT merged.user_id IS DISTINCT FROM a.user_id) merge
  WHERE merge.hidden IS NOT TRUE;
