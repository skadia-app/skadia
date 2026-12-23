-- Restores the previous rule: one virtual leg makes the activity virtual. The
-- trigger sync_system_flags_and_tags then sets the heatmap exclusion.
UPDATE activities parent
SET is_virtual = true
WHERE NOT parent.is_virtual
  AND EXISTS (
      SELECT 1 FROM activities leg
      WHERE leg.parent_id = parent.id AND leg.user_id = parent.user_id AND leg.is_virtual
        AND NOT EXISTS (
            SELECT 1 FROM activity_fusion_memberships m
            WHERE m.merged_id = parent.id AND m.source_id = leg.id
        )
  );
