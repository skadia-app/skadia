-- The heatmap now follows skadia_counted_activities: the parts of an excluded
-- multisport activity and the sources of a fused one no longer appear. The
-- counting_refresh job removes rows stored before; a secondary of a recording
-- group keeps its rows.
INSERT INTO counting_changes (user_id, activity_id)
SELECT a.user_id, a.id
FROM activities a
WHERE (EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = a.id)
       OR EXISTS (SELECT 1 FROM heatmap_points h WHERE h.activity_id = a.id))
  AND NOT EXISTS (
      SELECT 1 FROM skadia_activity_recordings r
      WHERE r.activity_id = a.id AND r.user_id = a.user_id AND NOT r.excluded_heatmap
  );
