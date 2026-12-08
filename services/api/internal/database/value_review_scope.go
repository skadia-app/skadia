package database

// valueReviewPartsSQL selects the ids of an activity and of the parts that
// hide under it in the activity list: multisport children, recording-group
// secondaries (with their children) and fusion sources. A value review item
// on any of them is listed on the visible activity and acted on with it.
//
// anchor is a SQL expression for the visible activity's id and userID one for
// the owning user; both may refer to outer columns or lateral aliases. Every
// subquery is scoped to userID, so a part never crosses the user boundary.
func valueReviewPartsSQL(anchor, userID string) string {
	// The group is read by the unique member key first, so the secondaries
	// are looked up from that one group, never from all secondaries.
	secondaries := `SELECT rs.activity_id FROM recording_group_members rs
		WHERE rs.group_id = (SELECT rp.group_id FROM recording_group_members rp WHERE rp.activity_id = ` + anchor + `)
		  AND rs.activity_id <> ` + anchor + `
		  AND EXISTS (SELECT 1 FROM activities sec
		              WHERE sec.id = rs.activity_id AND sec.user_id = ` + userID + ` AND sec.is_group_secondary)`
	return `SELECT ` + anchor + `::uuid AS id
		UNION ALL
		SELECT c.id FROM activities c
		WHERE c.parent_id = ` + anchor + ` AND c.user_id = ` + userID + `
		UNION ALL
		SELECT fm.source_id FROM activity_fusion_memberships fm
		WHERE fm.merged_id = ` + anchor + ` AND fm.user_id = ` + userID + `
		UNION ALL
		` + secondaries + `
		UNION ALL
		SELECT sc.id FROM activities sc
		WHERE sc.user_id = ` + userID + ` AND sc.parent_id IN (` + secondaries + `)`
}

// valueReviewOpenSQL is a condition on the activities row of the list query:
// the activity or one of its hidden parts (valueReviewPartsSQL) has an open
// value review item. It runs the other way round than valueReviewPartsSQL:
// from the user's few open items to the visible activities they belong to,
// so the open set is read once through its partial index instead of looking
// up the parts of every activity of the user. Both forms must stay in step.
//
// userID is the SQL expression of the owning user (the list queries bind it
// as $1).
//
// Decisions and hints share the table; hidden hints carry a NULL review state
// and never match. While a split in one step is pending (its elevation
// transition carries a split and has not failed), the elevation row is the
// interim fallback of that split, not an open review.
func valueReviewOpenSQL(userID string) string {
	// Group members next to the secondary s, to be read from the item's own
	// activity (itself) or from its parent (a child of the secondary).
	mates := func(secondary string) string {
		return `JOIN recording_group_members rs ON rs.activity_id = ` + secondary + `.id
		JOIN recording_group_members mate ON mate.group_id = rs.group_id AND mate.activity_id <> ` + secondary + `.id`
	}
	return `activities.id IN (
		WITH open_d AS (
			SELECT d.activity_id
			FROM activity_value_decisions d
			WHERE d.user_id = ` + userID + `
			  AND d.review_state = 'open'
			  AND NOT (d.metric = 'elevation' AND EXISTS (
				SELECT 1
				FROM activity_value_transitions t
				WHERE t.activity_id = d.activity_id
				  AND t.metric = 'elevation'
				  AND t.split_at IS NOT NULL
				  AND t.failed_code IS NULL
			  ))
		)
		SELECT o.activity_id FROM open_d o
		UNION ALL
		SELECT p.parent_id FROM open_d o
		JOIN activities p ON p.id = o.activity_id AND p.user_id = ` + userID + `
		WHERE p.parent_id IS NOT NULL
		UNION ALL
		SELECT fm.merged_id FROM open_d o
		JOIN activity_fusion_memberships fm ON fm.source_id = o.activity_id AND fm.user_id = ` + userID + `
		UNION ALL
		SELECT mate.activity_id FROM open_d o
		JOIN activities sec ON sec.id = o.activity_id AND sec.user_id = ` + userID + ` AND sec.is_group_secondary
		` + mates("sec") + `
		UNION ALL
		SELECT mate.activity_id FROM open_d o
		JOIN activities c ON c.id = o.activity_id AND c.user_id = ` + userID + `
		JOIN activities sec ON sec.id = c.parent_id AND sec.user_id = ` + userID + ` AND sec.is_group_secondary
		` + mates("sec") + `
	)`
}
