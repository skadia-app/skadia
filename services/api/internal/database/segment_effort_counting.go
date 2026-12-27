package database

import "github.com/skadia-app/skadia/services/api/internal/accesssql"

// Which activities count is decided by the views in activity_counting.go. Several
// devices can record the same ride, and only one of them counts on a segment.

// effortCountingJoin adds to each effort se, as counting, what
// skadia_activity_contributions says about its recording: whether it counts,
// the recording it belongs to (top_id, for a leg its multisport activity) and
// the outing, named after its primary recording. shown_to_others is false for
// the other recordings of an outing whose primary is not public;
// device_started_at is their start and NULL for the primary. The columns are NULL
// for the source of a fused activity, whose result counts instead. OFFSET 0 keeps
// the planner from joining the whole view, whose size it underestimates: the
// recording of each effort is looked up by its id.
const effortCountingJoin = `
	LEFT JOIN LATERAL (
		SELECT c.in_segments, c.top_id, c.outing_id,
		       c.top_id = c.outing_id
		       OR (SELECT visibility = 'public' FROM activities WHERE id = c.outing_id) AS shown_to_others,
		       CASE WHEN c.top_id <> c.outing_id THEN (SELECT started_at FROM activities WHERE id = c.top_id) END AS device_started_at
		FROM skadia_activity_contributions c
		WHERE c.activity_id = se.activity_id AND c.user_id IS NOT DISTINCT FROM se.user_id
		OFFSET 0
	) counting ON true`

// chosenRecordingSQL holds for the efforts of the one recording that stands for
// its outing on a segment, in each direction: the primary if it has a time
// there, or else the first of the others to start. Devices never measure exactly
// the same, so their times cannot be compared one by one. The primary is chosen
// even if its effort is excluded, since another device rode the same course; the
// others need an effort that counts.
const chosenRecordingSQL = `counting.top_id = FIRST_VALUE(counting.top_id) OVER (
		PARTITION BY counting.outing_id, se.segment_id, se.is_reverse
		ORDER BY (counting.in_segments OR counting.top_id = counting.outing_id) DESC,
		         (counting.top_id = counting.outing_id) DESC, counting.device_started_at, counting.top_id
	)`

// effortCopyOrderSQL puts first the copy of a traversal stored twice that stands
// for it: one that may have a place on the leaderboard, or else the oldest.
const effortCopyOrderSQL = `se.in_leaderboard IS TRUE DESC, se.created_at, se.id`

// distinctCountingEffortSQL holds for one effort of each traversal within a
// recording and its legs, unless it is excluded: a repeated match can store the
// same traversal twice. partition names further columns that keep efforts apart,
// or is empty.
func distinctCountingEffortSQL(partition string) string {
	if partition != "" {
		partition += ", "
	}
	return `(counting.in_segments IS TRUE AND ROW_NUMBER() OVER (
		PARTITION BY counting.in_segments, se.segment_id, ` + partition + `counting.top_id, se.started_at, se.elapsed_time_s, se.is_reverse
		ORDER BY ` + effortCopyOrderSQL + `
	) = 1)`
}

// effortCountsSQL holds for the efforts that count: those of the chosen
// recording, each traversal once. It expects segment_efforts as se and
// effortCountingJoin. The recording is chosen among the rows of the query, so a
// condition that may differ between the recordings of an outing belongs outside.
// So that the copy of a traversal which meets such a condition is kept, partition
// names it, unless it is in_leaderboard, which effortCopyOrderSQL covers. The
// choice does not depend on partition.
func effortCountsSQL(partition string) string {
	return `(` + chosenRecordingSQL + ` AND ` + distinctCountingEffortSQL(partition) + `)`
}

// distinctEffortSQL holds for one effort of each traversal within an activity: a
// repeated match can store the same traversal twice. It expects segment_efforts
// as se.
const distinctEffortSQL = `(ROW_NUMBER() OVER (
		PARTITION BY se.activity_id, se.segment_id, se.started_at, se.elapsed_time_s, se.is_reverse
		ORDER BY ` + effortCopyOrderSQL + `
	) = 1)`

// CountedEffortsOfUserSQL is a subquery for FROM with the efforts of one user that
// count, with all columns of segment_efforts. user is the parameter of the query
// with the id of the user.
func CountedEffortsOfUserSQL(user string) string {
	return `(
		SELECT * FROM (
			SELECT se.*, ` + effortCountsSQL("") + ` AS counts
			FROM segment_efforts se` + effortCountingJoin + `
			WHERE se.user_id = ` + user + ` AND se.superseded_at IS NULL
		) own_efforts
		WHERE counts
	)`
}

// effortEligibleSQL holds for an effort its segment lets into the leaderboards.
// It expects the segment as s.
func effortEligibleSQL(effort string) string {
	return effort + `.in_leaderboard AND ` + effort + `.leaderboard_contract_key = ` + segmentCourseContractSQL("s.course_kind")
}

// effortOutsideZonesSQL holds for an effort that no privacy zone keeps from
// others. Each recording counts by its own points.
func effortOutsideZonesSQL(effort string) string {
	return `NOT ` + effort + `.in_privacy_zone`
}

// effortCountsPubliclySQL decides which efforts the leaderboards, the stored
// ranks and the counts for everyone include. It expects effortCountingJoin.
// When an account is deleted or restored, a trigger queues the segments it rode
// for new ranks and counts.
func effortCountsPubliclySQL(effort, activity string) string {
	return `(` + activity + `.visibility = 'public' AND counting.shown_to_others IS TRUE AND ` + effortOutsideZonesSQL(effort) + ` AND ` + accesssql.AccountNotDeletedSQL(effort+".user_id") + `)`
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
func effortRanksSQL(byGroup bool) string {
	partition := "leaderboard_sport_type, leaderboard_direction, "
	if byGroup {
		partition = "equivalence_group_id, " + partition
	}
	return `
	CASE WHEN counts AND counts_publicly THEN ROW_NUMBER() OVER (
		PARTITION BY ` + partition + `counts AND counts_publicly
		ORDER BY ` + effortOrderSQL + `
	) END AS public_rank,
	CASE WHEN counts THEN ROW_NUMBER() OVER (
		PARTITION BY ` + partition + `counts, user_id
		ORDER BY ` + effortOrderSQL + `
	) END AS own_rank`
}

// ownEffortCountsSQL is a lateral subquery with the efforts of one user on one
// segment that count: ridden_count is their number, private_ridden_count the
// number of those that segments.effort_count leaves out. Only the user
// themselves may see it.
func ownEffortCountsSQL(segmentID, userID string) string {
	return `LATERAL (
		SELECT COUNT(*) FILTER (WHERE counts)::int AS ridden_count,
		       COUNT(*) FILTER (WHERE counts AND NOT counts_publicly)::int AS private_ridden_count
		FROM (
			SELECT ` + effortCountsPubliclySQL("se", "a") + ` AS counts_publicly,
			       ` + effortCountsSQL("") + ` AS counts
			FROM segment_efforts se
			JOIN activities a ON se.activity_id = a.id` + effortCountingJoin + `
			WHERE se.segment_id = ` + segmentID + `
			  AND se.user_id = ` + userID + `
			  AND se.superseded_at IS NULL
		) own_efforts
	)`
}
