package database

// visibleActivityFilter counts each recording once: it drops the secondaries of
// a recording group, the hidden sources of a fusion, and the legs of either.
// Sources merged outside a group point at the result. Sources of a group stay
// hidden after the group is dissolved or the result joins another one. While
// they share a group with a secondary result they follow their own flag, so a
// source chosen as the primary counts instead of the result. A source that is
// itself the leg of another activity follows that activity. Multisport legs
// inherit their immediate parent's visibility.
const visibleActivityFilter = `NOT a.is_group_secondary
    AND NOT EXISTS (
        SELECT 1 FROM activities source
        JOIN activity_fusion_memberships fm
          ON fm.source_id = source.id AND fm.user_id = source.user_id
        JOIN activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
        WHERE source.user_id = a.user_id AND source.id IN (a.id, a.parent_id)
          AND (source.parent_id = fm.merged_id
               OR (source.parent_id IS NULL AND NOT (merged.is_group_secondary AND EXISTS (
                   SELECT 1 FROM recording_group_members sm
                   JOIN recording_group_members mm ON mm.group_id = sm.group_id
                   WHERE sm.activity_id = source.id AND mm.activity_id = merged.id
               ))))
    )
    AND NOT EXISTS (
        SELECT 1 FROM activities parent
        WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
          AND parent.is_group_secondary
    )`

// VisibleActivitySQL returns the condition that selects visible recordings.
// Aggregates over activities use it so that merged and grouped recordings are
// not counted twice. The activity list and best efforts have their own rule,
// which also leaves out a source chosen as the primary of its group. The
// activity row must be aliased as a.
func VisibleActivitySQL() string {
	return visibleActivityFilter
}
