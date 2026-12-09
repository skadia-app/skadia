package database

import (
	"context"
	"fmt"
	"time"
)

// ValueReviewPartKind says how a part hides under the activity it is listed
// with.
type ValueReviewPartKind string

const (
	// ValueReviewPartMultisportChild is a part of a multisport activity.
	ValueReviewPartMultisportChild ValueReviewPartKind = "multisport_child"
	// ValueReviewPartGroupSecondary is another device's recording in the
	// same recording group.
	ValueReviewPartGroupSecondary ValueReviewPartKind = "group_secondary"
	// ValueReviewPartGroupSecondaryChild is a multisport part of another
	// device's recording in the same recording group.
	ValueReviewPartGroupSecondaryChild ValueReviewPartKind = "group_secondary_child"
	// ValueReviewPartFusionSource is a source of a merged activity.
	ValueReviewPartFusionSource ValueReviewPartKind = "fusion_source"
)

// ValueReviewOpenPart is a hidden part of an activity (valueReviewPartsSQL)
// with open value review items (valueReviewOpenItemsSQL).
type ValueReviewOpenPart struct {
	ActivityID string              `json:"activity_id"`
	Kind       ValueReviewPartKind `json:"kind"`
	// DisplayTitle is the title shown for the activity (manual or automatic
	// by the user's settings); null without one.
	DisplayTitle *string   `json:"display_title"`
	SportType    string    `json:"sport_type"`
	SubType      *string   `json:"sub_type"`
	StartedAt    time.Time `json:"started_at"`
	// Metrics are the metrics with an open item, sorted.
	Metrics []string `json:"metrics"`
}

// valueReviewPartsSQL selects the ids of an activity and of the parts that
// hide under it in the activity list: multisport children, recording-group
// secondaries (with their children) and fusion sources. A value review item
// on any of them is listed on the visible activity and acted on with it.
//
// anchor is a SQL expression for the visible activity's id and userID one for
// the owning user; both may refer to outer columns or lateral aliases. Every
// subquery is scoped to userID, so a part never crosses the user boundary.
//
// The rows are (id, kind): kind is 'self' for the anchor and one of the
// ValueReviewPartKind values for a part. A legacy fusion source hangs under
// the merged activity by parent_id as well, so it comes once as
// multisport_child and once as fusion_source; ValueReviewOpenParts resolves
// that.
func valueReviewPartsSQL(anchor, userID string) string {
	// The group is read by the unique member key first, so the secondaries
	// are looked up from that one group, never from all secondaries.
	secondaries := `SELECT rs.activity_id AS id FROM recording_group_members rs
		WHERE rs.group_id = (SELECT rp.group_id FROM recording_group_members rp WHERE rp.activity_id = ` + anchor + `)
		  AND rs.activity_id <> ` + anchor + `
		  AND EXISTS (SELECT 1 FROM activities sec
		              WHERE sec.id = rs.activity_id AND sec.user_id = ` + userID + ` AND sec.is_group_secondary)`
	return `SELECT ` + anchor + `::uuid AS id, 'self'::text AS kind
		UNION ALL
		SELECT c.id, 'multisport_child' FROM activities c
		WHERE c.parent_id = ` + anchor + ` AND c.user_id = ` + userID + `
		UNION ALL
		SELECT fm.source_id, 'fusion_source' FROM activity_fusion_memberships fm
		WHERE fm.merged_id = ` + anchor + ` AND fm.user_id = ` + userID + `
		UNION ALL
		SELECT gs.id, 'group_secondary' FROM (` + secondaries + `) gs
		UNION ALL
		SELECT sc.id, 'group_secondary_child' FROM activities sc
		WHERE sc.user_id = ` + userID + ` AND sc.parent_id IN (` + secondaries + `)`
}

// valueReviewOpenItemsSQL selects the user's open value review items as
// (activity_id, metric). Decisions and hints share the table; hidden hints
// carry a NULL review state and never match. While a split in one step is
// pending (its elevation transition carries a split and has not failed), the
// elevation row is the interim fallback of that split, not an open review.
//
// userID is the SQL expression of the owning user.
func valueReviewOpenItemsSQL(userID string) string {
	return `SELECT d.activity_id, d.metric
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
			  ))`
}

// valueReviewOpenSQL is a condition on the activities row of the list query:
// the activity or one of its hidden parts (valueReviewPartsSQL) has an open
// value review item. It runs the other way round than valueReviewPartsSQL:
// from the user's few open items to the visible activities they belong to,
// so the open set is read once through its partial index instead of looking
// up the parts of every activity of the user. Both forms must stay in step.
//
// userID is the SQL expression of the owning user (the list queries bind it
// as $1). What counts as open is valueReviewOpenItemsSQL.
func valueReviewOpenSQL(userID string) string {
	// Group members next to the secondary s, to be read from the item's own
	// activity (itself) or from its parent (a child of the secondary).
	mates := func(secondary string) string {
		return `JOIN recording_group_members rs ON rs.activity_id = ` + secondary + `.id
		JOIN recording_group_members mate ON mate.group_id = rs.group_id AND mate.activity_id <> ` + secondary + `.id`
	}
	return `activities.id IN (
		WITH open_d AS (
			` + valueReviewOpenItemsSQL(userID) + `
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

// ValueReviewOpenParts returns the hidden parts of the user's activity that
// have open value review items, oldest first: the parts for which the open
// value review list shows the activity (valueReviewOpenSQL). The activity's
// own items are not included. A part found in two ways (a legacy fusion
// source also hangs under the merged activity by parent_id) is returned once,
// as a fusion source first, then as a group secondary.
func (db *DB) ValueReviewOpenParts(ctx context.Context, userID, activityID string) ([]ValueReviewOpenPart, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH open_d AS (
			`+valueReviewOpenItemsSQL("$1::uuid")+`
		), part AS (
			SELECT DISTINCT ON (p.id) p.id, p.kind
			FROM (`+valueReviewPartsSQL("$2::uuid", "$1::uuid")+`) p
			WHERE p.kind <> 'self'
			ORDER BY p.id, CASE p.kind
				WHEN 'fusion_source' THEN 0
				WHEN 'group_secondary' THEN 1
				WHEN 'group_secondary_child' THEN 2
				ELSE 3 END
		)
		SELECT a.id::text, part.kind, NULLIF(`+ActivityDisplayTitleSQL("a")+`, ''), a.sport_type, a.sub_type,
		       a.started_at, array_agg(DISTINCT o.metric ORDER BY o.metric)
		FROM part
		JOIN activities a ON a.id = part.id AND a.user_id = $1::uuid
		JOIN open_d o ON o.activity_id = part.id
		GROUP BY a.id, part.kind
		ORDER BY a.started_at, a.id`, userID, activityID)
	if err != nil {
		return nil, fmt.Errorf("query value review open parts: %w", err)
	}
	defer rows.Close()
	out := []ValueReviewOpenPart{}
	for rows.Next() {
		var p ValueReviewOpenPart
		if err := rows.Scan(&p.ActivityID, &p.Kind, &p.DisplayTitle, &p.SportType, &p.SubType, &p.StartedAt, &p.Metrics); err != nil {
			return nil, fmt.Errorf("scan value review open part: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read value review open parts: %w", err)
	}
	return out, nil
}
