-- A multisport activity used to be virtual as soon as one of its legs was. It is
-- virtual only if all of them are. Its exclusion from the heatmap goes with the
-- flag: it can only come from it, since it is locked for virtual activities.
UPDATE activities parent
SET is_virtual = false, exclude_from_heatmap = false
WHERE parent.is_virtual
  AND EXISTS (
      SELECT 1 FROM activities leg
      WHERE leg.parent_id = parent.id AND leg.user_id = parent.user_id AND NOT leg.is_virtual
        AND NOT EXISTS (
            SELECT 1 FROM activity_fusion_memberships m
            WHERE m.merged_id = parent.id AND m.source_id = leg.id
        )
  );
