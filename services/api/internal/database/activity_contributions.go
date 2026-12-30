package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Several recordings can belong to one outing: the legs of a multisport
// activity and the devices of a recording group. Each may carry something the
// others lack, such as a tag or a summit, but the outing counts once. The view
// skadia_outing_contributions leads from every recording to its outing and says
// whether that outing counts, which are the outings of CountedOutingsSQL. The
// function contributionsSQL reads it once per query, for a whole account: it has
// to look at all recordings of the user anyway.

// outingAreaColumns are the columns of skadia_outing_contributions that say
// whether an outing counts. The view has them for these areas only.
var outingAreaColumns = map[CountingArea]string{
	CountingTotals: "outing_totals",
	CountingPlaces: "outing_places",
}

// contributionsSQL returns the common table expression contributions, without
// WITH. It has the recordings of all outings of the user that count in the area,
// which is CountingTotals or CountingPlaces: activity_id, outing_id, the id of
// the activity that stands for the outing, and contributes, which is false for a
// recording that is itself left out of the area. user is the parameter of the
// query with the id of the user.
//
// Join it only with a lookup by activity_id. Right after a large import the
// planner expects a single row and may otherwise read all of it for each row of
// another table.
func contributionsSQL(area CountingArea, user string) string {
	return `contributions AS MATERIALIZED (
        SELECT c.activity_id, c.outing_id, c.` + countingAreaColumns[area] + ` AS contributes
        FROM skadia_outing_contributions c
        WHERE c.user_id = ` + user + ` AND c.` + outingAreaColumns[area] + `
    )`
}

// recordingsOfOutingsSQL returns a query for all recordings of the user with their
// outings, activity_id and outing_id, also those that do not count anywhere. user
// is the parameter of the query with the id of the user.
func recordingsOfOutingsSQL(user string) string {
	return `SELECT activity_id, outing_id FROM skadia_activity_contributions WHERE user_id = ` + user
}

// MatchingRecordingsSQL returns activity_id and outing_id for each recording
// whose activity row a meets condition. It includes the same legs and devices
// as OutingsWithSQL, so callers can also explain which recording matched.
func MatchingRecordingsSQL(user, condition string) string {
	return matchingRecordingsSQL("("+recordingsOfOutingsSQL(user)+")", user, condition)
}

// recordings may also name a materialized set shared by several conditions.
// Both sets and those within the condition are read once and looked up for each
// row. IS TRUE keeps the planner from joining them, as it might compare every
// recording with every other then, see contributionsSQL.
func matchingRecordingsSQL(recordings, user, condition string) string {
	return `SELECT r.activity_id, r.outing_id FROM ` + recordings + ` r
        WHERE (r.activity_id IN (SELECT a.id FROM activities a WHERE a.user_id = ` + user + ` AND (` + condition + `) IS TRUE)) IS TRUE`
}

func outingsOfRecordingsSQL(recordings, user, condition string) string {
	return "SELECT outing_id FROM (" + matchingRecordingsSQL(recordings, user, condition) + ") matched"
}

// OutingsWithSQL is the condition that an activity stands for an outing of which
// at least one recording meets the condition on its activity row a: itself, a leg
// or another device of a recording group. OutingFilter.Any has the same rule. user
// is the parameter of the query with the id of the user. The activity row must be
// aliased as a.
func OutingsWithSQL(user, condition string) string {
	return `(a.id IN (` + outingsOfRecordingsSQL("("+recordingsOfOutingsSQL(user)+")", user, condition) + `)) IS TRUE`
}

// TagActivityCountsSQL returns a query for the number of activities with a tag:
// tag_id and activity_count, without the tags that have none. A tag at any
// recording is a tag of the outing, also at one that is itself left out of the
// statistics (OutingFilter.Any has the same rule), but an outing that does not
// count is left out. user is the parameter of the query with the id of the user.
// tags are the ids of the tags to count, as the operand of IN, or empty for all.
func TagActivityCountsSQL(user, tags string) string {
	return `WITH ` + contributionsSQL(CountingTotals, user) + ` ` + tagCountsOfContributionsSQL(tags)
}

// tagCountsOfContributionsSQL is TagActivityCountsSQL for a query that has the
// expression contributions already.
func tagCountsOfContributionsSQL(tags string) string {
	assigned := `JOIN activity_tags at ON at.activity_id = c.activity_id`
	if tags != "" {
		// OFFSET 0 keeps the lookup per recording, see contributionsSQL.
		assigned = `CROSS JOIN LATERAL (
            SELECT tag_id FROM activity_tags
            WHERE activity_id = c.activity_id AND tag_id IN (` + tags + `)
            OFFSET 0
        ) at`
	}
	return `SELECT at.tag_id, count(DISTINCT c.outing_id)::int AS activity_count
        FROM contributions c ` + assigned + `
        GROUP BY at.tag_id`
}

// tagNameCountsOfContributionsSQL returns a query for the number of activities
// with names in activities.tags: name and activity_count. user and names are the
// parameters of the query with the id of the user and the array of names. The
// query needs the expression contributions.
func tagNameCountsOfContributionsSQL(user, names string) string {
	// The set of recordings that have a name at all saves most of the lookups.
	return `SELECT named.name, count(DISTINCT c.outing_id)::int AS activity_count
        FROM contributions c CROSS JOIN LATERAL (
            SELECT unnest(a.tags) AS name FROM activities a WHERE a.id = c.activity_id OFFSET 0
        ) named
        WHERE (c.activity_id IN (
            SELECT id FROM activities WHERE user_id = ` + user + ` AND tags && ` + names + `::text[]
        )) IS TRUE
          AND named.name = ANY(` + names + `::text[])
        GROUP BY named.name`
}

// GroupTags returns the tags that other recordings of the same outing have and
// the activity itself lacks, one entry per tag. A multisport activity shows those
// of its legs and of the other devices of its recording group, a second device
// those of the primary with its legs and of the other devices. A leg shows only
// its own, and so does the hidden source of a merge.
//
// If several recordings have a tag, the entry names an own leg before the primary
// and that before the others in the order of their start.
func (db *DB) GroupTags(ctx context.Context, userID, activityID string) ([]model.GroupTag, error) {
	return groupTags(ctx, db.Pool, userID, activityID)
}

func groupTags(ctx context.Context, q Querier, userID, activityID string) ([]model.GroupTag, error) {
	rows, err := q.Query(ctx, `
        SELECT tag_id, name, activity_id, source FROM (`+otherTagsSQL+`) other
		ORDER BY lower(name), tag_id
	`, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("get tags of the other recordings: %w", err)
	}
	tags, err := pgx.CollectRows(rows, pgx.RowToStructByPos[model.GroupTag])
	if err != nil {
		return nil, fmt.Errorf("get tags of the other recordings: %w", err)
	}
	return tags, nil
}

// The view tells which recordings belong to the outing. It would have to read
// the whole account to find them, so the query looks up those that can: legs of
// the outing, and the groups of which it or one of its legs is the primary.
// The caller supplies own(outing_id, user_id), then verifies the candidates
// against the view before using them.
const outingRecordingCandidatesSQL = `
		outing AS MATERIALIZED (
			SELECT outing_id AS id, user_id FROM own
			UNION SELECT leg.id, leg.user_id FROM own JOIN activities leg
				ON leg.parent_id = own.outing_id AND leg.user_id = own.user_id
		), devices AS MATERIALIZED (
			SELECT id, user_id FROM outing
			UNION SELECT device.id, device.user_id
			FROM outing
			JOIN recording_groups grp ON grp.primary_activity_id = outing.id
			JOIN recording_group_members member ON member.group_id = grp.id
			JOIN activities device ON device.id = member.activity_id AND device.user_id = outing.user_id
		), candidates AS MATERIALIZED (
			SELECT id FROM devices
			UNION SELECT leg.id FROM devices JOIN activities leg
				ON leg.parent_id = devices.id AND leg.user_id = devices.user_id
		)`

const otherTagsSQL = `
		WITH own AS MATERIALIZED (
			SELECT c.outing_id, c.user_id FROM skadia_activity_contributions c
			WHERE c.activity_id = $1 AND c.top_id = $1 AND c.user_id IS NOT DISTINCT FROM $2::uuid
		), ` + outingRecordingCandidatesSQL + `
		SELECT tag_id, name, activity_id, source, is_system, assigned_by FROM (
			SELECT DISTINCT ON (t.id) t.id::text AS tag_id, t.name, recording.id::text AS activity_id,
			       CASE WHEN c.top_id = $1 THEN 'part' ELSE 'recording' END AS source, t.is_system, at.assigned_by
			FROM own
			CROSS JOIN candidates
			CROSS JOIN LATERAL (
				SELECT c.top_id FROM skadia_activity_contributions c
				WHERE c.activity_id = candidates.id AND c.outing_id = own.outing_id AND c.user_id IS NOT DISTINCT FROM $2::uuid
				OFFSET 0
			) c
			JOIN activities recording ON recording.id = candidates.id
			JOIN activity_tags at ON at.activity_id = recording.id
			JOIN tags t ON t.id = at.tag_id AND t.user_id = $2
			WHERE recording.id <> $1 AND recording.user_id = $2
			  AND NOT EXISTS (SELECT 1 FROM activity_tags mine WHERE mine.activity_id = $1 AND mine.tag_id = t.id)
			ORDER BY t.id, c.top_id = $1 DESC, recording.id = own.outing_id DESC, recording.started_at, recording.id
		) tagged`

// RecordingTagsTx returns a page of distinct assignments in the caller's
// snapshot. A missing recording produces no row, even for an empty page.
func RecordingTagsTx(ctx context.Context, tx pgx.Tx, userID, activityID string, offset int64) ([]map[string]any, int64, error) {
	var tags []map[string]any
	var total int64
	err := tx.QueryRow(ctx, `
		WITH assignments AS MATERIALIZED (
			SELECT t.id::text AS tag_id, t.name, 'own' AS source, t.is_system, at.assigned_by
			FROM activity_tags at JOIN tags t ON t.id = at.tag_id AND t.user_id = $2
			WHERE at.activity_id = $1
			UNION ALL
			SELECT tag_id, name, source, is_system, assigned_by FROM (`+otherTagsSQL+`) other
		)
		SELECT (SELECT count(*) FROM assignments),
		       (SELECT COALESCE(jsonb_agg(page), '[]') FROM (
		             SELECT tag_id, name, source, is_system, assigned_by
		             FROM assignments
		             ORDER BY source = 'own' DESC, lower(name), tag_id
		             LIMIT 10 OFFSET $3
		       ) page)
		FROM activities WHERE id = $1 AND user_id = $2`, activityID, userID, offset).Scan(&total, &tags)
	return tags, total, err
}
