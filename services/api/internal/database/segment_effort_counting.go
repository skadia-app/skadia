package database

// Several devices can record the same ride. Their recordings form a group, and
// each traversal of a segment counts once per group.

// canonicalEffortRankSQL numbers the efforts of one traversal; the effort with
// number 1 counts. It expects segment_efforts as se, recording_groups as rg
// and the activity under the given alias. partition names further columns that
// keep efforts apart, or is empty.
func canonicalEffortRankSQL(activity, partition string) string {
	if partition != "" {
		partition += ", "
	}
	return `ROW_NUMBER() OVER (
		PARTITION BY ` + partition + `COALESCE(rg.id::text, ` + activity + `.id::text), se.started_at, se.elapsed_time_s, se.is_reverse
		ORDER BY
			CASE
				WHEN rg.primary_activity_id IS NOT NULL AND ` + activity + `.id = rg.primary_activity_id THEN 0
				WHEN COALESCE(` + activity + `.is_group_secondary, false) = false THEN 1
				ELSE 2
			END,
			se.created_at ASC,
			se.id ASC
	)`
}

// effortOutsideZonesSQL holds for an effort that no privacy zone keeps from
// others. Each recording counts by its own points.
func effortOutsideZonesSQL(effort string) string {
	return `NOT ` + effort + `.in_privacy_zone`
}

// effortCountsPubliclySQL decides which efforts the leaderboards, the stored
// ranks and the counts for everyone include. When an account is deleted or
// restored, a trigger queues the segments it rode for new ranks and counts.
func effortCountsPubliclySQL(effort, activity string) string {
	return `(` + activity + `.visibility = 'public' AND ` + effortOutsideZonesSQL(effort) + ` AND ` + accountNotDeletedSQL(effort+".user_id") + `)`
}

// effortNotHeldSQL holds unless the efforts of the rider wait for a check
// against a new zone. The stored ranks ignore this: they would all have to
// change twice for every new zone.
func effortNotHeldSQL(effort string) string {
	return effort + `.user_id <> ALL (ARRAY(SELECT DISTINCT user_id FROM segment_effort_zone_checks WHERE hold))`
}

// effortOrderSQL is the order on a leaderboard. Of equal times, the earlier ride
// comes first.
const effortOrderSQL = `elapsed_time_s, started_at, id`

// effortRanksSQL ranks the efforts of one segment. public_rank covers the
// efforts everyone may see, own_rank all efforts of one rider: they see their
// own best time even if others do not see the effort. Efforts that do not count
// have no rank. It expects the columns counts, counts_publicly,
// equivalence_group_id, leaderboard_sport_type, leaderboard_direction, user_id
// and those of effortOrderSQL.
//
// Ranking takes a single pass. If the ranks were joined to the efforts, the
// planner would misjudge the size and take minutes for a large segment.
const effortRanksSQL = `
	CASE WHEN counts AND counts_publicly THEN ROW_NUMBER() OVER (
		PARTITION BY equivalence_group_id, leaderboard_sport_type, leaderboard_direction, counts AND counts_publicly
		ORDER BY ` + effortOrderSQL + `
	) END AS public_rank,
	CASE WHEN counts THEN ROW_NUMBER() OVER (
		PARTITION BY equivalence_group_id, leaderboard_sport_type, leaderboard_direction, counts, user_id
		ORDER BY ` + effortOrderSQL + `
	) END AS own_rank`

// ownEffortCountsSQL is a lateral subquery with the efforts of one user on one
// segment: ridden_count counts all of them, private_ridden_count those that
// segments.effort_count leaves out. Only the user themselves may see it.
func ownEffortCountsSQL(segmentID, userID string) string {
	return `LATERAL (
		SELECT COUNT(*) FILTER (WHERE rn = 1)::int AS ridden_count,
		       COUNT(*) FILTER (WHERE rn = 1 AND NOT counts_publicly)::int AS private_ridden_count
		FROM (
			SELECT ` + effortCountsPubliclySQL("se", "a") + ` AS counts_publicly,
			       ` + canonicalEffortRankSQL("a", "") + ` AS rn
			FROM segment_efforts se
			JOIN activities a ON se.activity_id = a.id
			LEFT JOIN recording_group_members rgm ON rgm.activity_id = a.id
			LEFT JOIN recording_groups rg ON rg.id = rgm.group_id
			WHERE se.segment_id = ` + segmentID + `
			  AND a.user_id = ` + userID + `
			  AND se.superseded_at IS NULL
		) own_efforts
	)`
}
