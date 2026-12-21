package database

// visibleActivityFilter counts each recording once: it drops the secondaries of
// a recording group, the hidden sources of a fusion, and the legs of either.
// A fusion membership hides a source only while its parent points at that same
// owner's result. A source chosen as the primary of its recording group keeps
// counting, because the fused result is then the secondary. Multisport legs
// inherit their immediate parent's visibility.
const visibleActivityFilter = `NOT a.is_group_secondary
    AND NOT EXISTS (
        SELECT 1 FROM activities source
        JOIN activity_fusion_memberships fm
          ON fm.source_id = source.id AND fm.user_id = source.user_id
        JOIN activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
        WHERE source.user_id = a.user_id AND source.id IN (a.id, a.parent_id)
          AND source.parent_id = fm.merged_id
    )
    AND NOT EXISTS (
        SELECT 1 FROM activities parent
        WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
          AND parent.is_group_secondary
    )`

// VisibleActivitySQL returns the condition that selects visible recordings.
// Every aggregate over activities uses it so that merged and grouped recordings
// are not counted twice. The activity row must be aliased as a.
func VisibleActivitySQL() string {
	return visibleActivityFilter
}
