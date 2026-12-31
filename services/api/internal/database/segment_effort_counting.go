package database

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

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

// effortCopiesSQL is the window over the stored copies of a traversal within a
// recording and its legs: a repeated match can store the same traversal twice.
// partition names further columns that keep efforts apart, or is empty.
func effortCopiesSQL(partition string) string {
	if partition != "" {
		partition += ", "
	}
	return `PARTITION BY counting.in_segments, se.segment_id, ` + partition + `counting.top_id, se.started_at, se.elapsed_time_s, se.is_reverse
		ORDER BY ` + effortCopyOrderSQL
}

// distinctCountingEffortSQL holds for one effort of each traversal
// (effortCopiesSQL), unless it is excluded.
func distinctCountingEffortSQL(partition string) string {
	return `(counting.in_segments IS TRUE AND ROW_NUMBER() OVER (
		` + effortCopiesSQL(partition) + `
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

// effortCountsPubliclySQL decides which efforts the leaderboards and the counts
// for everyone include. It expects effortCountingJoin. When an account is
// deleted or restored, a trigger queues the segments it rode for new counts.
func effortCountsPubliclySQL(effort, activity string) string {
	return `(` + activity + `.visibility = 'public' AND counting.shown_to_others IS TRUE AND ` + effortOutsideZonesSQL(effort) + ` AND ` + accesssql.AccountNotDeletedSQL(effort+".user_id") + `)`
}

// effortNotHeldSQL holds unless the efforts of the rider wait for a check
// against a new zone. The counts stored with a segment ignore this: they would
// have to change twice for every new zone.
func effortNotHeldSQL(effort string) string {
	return effort + `.user_id <> ALL (ARRAY(SELECT DISTINCT user_id FROM segment_effort_zone_checks WHERE hold))`
}

// leaderboardGroupSQL is the comparison group of an effort: the live membership of
// its version, else the group stored with the effort.
const leaderboardGroupSQL = "COALESCE(current_gv.group_id, se.leaderboard_equivalence_group_id)"

// activitySubTypeSQL is the subtype of an activity as filters and leaderboards
// name it. Activities without one are stored in several ways.
func activitySubTypeSQL(activity string) string {
	return `COALESCE(NULLIF(` + activity + `.sub_type, ''), '` + sport.ParentOnlySubTypeSentinel + `')`
}

// activityElectricSQL says whether an activity used an electric motor.
func activityElectricSQL(activity string) string {
	return `COALESCE(` + activity + `.is_electric, false)`
}

// rankedEffortSQL holds for an effort that belongs to a ranking: its segment
// lets it into the leaderboards and its version has a comparison group. A
// ranking is a segment, a sport, a direction and a comparison group.
func rankedEffortSQL() string {
	return effortEligibleSQL("se") + " AND " + leaderboardGroupSQL + " IS NOT NULL"
}

// rankingCopiesSQL lets a traversal that is stored more than once count once in
// each ranking (effortSelection.copies).
const rankingCopiesSQL = leaderboardGroupSQL + ", se.leaderboard_sport_type"

// effortGearJoinSQL joins to each effort gear_id, gear_name and gear_type of
// used_gear: the primary gear its activity has now, not the one stored with the
// effort when it was matched. Join it to the chosen rows, unless they are chosen
// by gear.
func effortGearJoinSQL(efforts string) string {
	return `
		LEFT JOIN LATERAL (
			SELECT g.id AS gear_id, g.name AS gear_name, g.type AS gear_type
			FROM activity_gear_assignments aga
			JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
			WHERE aga.activity_id = ` + efforts + `.activity_id AND aga.user_id = ` + efforts + `.user_id AND aga.role_key = 'primary'
		) used_gear ON true`
}

// checkEffortFilter fills in the defaults of a filter and checks its values.
// Gear is not checked: a filter by the gear of somebody else or by an id that
// does not exist finds nothing.
func checkEffortFilter(f *model.SegmentEffortFilter, sportType string) error {
	f.ElectricMode = cmp.Or(strings.TrimSpace(f.ElectricMode), "all")
	if f.ElectricMode != "all" && f.ElectricMode != "exclude_electric" && f.ElectricMode != "only_electric" {
		return fmt.Errorf("%w: invalid leaderboard electric mode", ErrSegmentValidation)
	}
	f.SubType = strings.TrimSpace(f.SubType)
	return validateLeaderboardSubType(sportType, f.SubType)
}

// validateLeaderboardSubType accepts the subtypes of the sport, or of any sport
// if none is given.
func validateLeaderboardSubType(sportType, subType string) error {
	if subType == "" || subType == sport.ParentOnlySubTypeSentinel {
		return nil
	}
	sports := sport.AllSports()
	if sportType != "" {
		def, _ := sport.GetSportDef(sportType)
		sports = []sport.SportDef{def}
	}
	for _, def := range sports {
		if _, ok := def.SubTypes[subType]; ok {
			return nil
		}
	}
	return fmt.Errorf("%w: unknown leaderboard subtype", ErrSegmentValidation)
}

// effortFilterSQL returns the conditions of a filter on the efforts of
// segmentEffortsSQL and the join they need. The conditions belong into
// effortSelection.condition: which recording of an outing counts is decided
// first. day is the SQL for the day an activity began.
func effortFilterSQL(f model.SegmentEffortFilter, day string, args *segmentQueryArgs) (conditions []string, join string) {
	if f.IsReverse != nil {
		conditions = append(conditions, effectiveEffortIsReverseSQL("se", "sv", "ref_sv")+" = "+args.bind(*f.IsReverse))
	}
	if f.GearID != "" {
		join = effortGearJoinSQL("se")
		if f.GearID == model.NoGear {
			conditions = append(conditions, "used_gear.gear_id IS NULL")
		} else {
			conditions = append(conditions, "used_gear.gear_id::text = lower("+args.bind(f.GearID)+")")
		}
	}
	switch f.ElectricMode {
	case "exclude_electric":
		conditions = append(conditions, "NOT "+activityElectricSQL("act"))
	case "only_electric":
		conditions = append(conditions, activityElectricSQL("act"))
	}
	if f.SubType != "" {
		conditions = append(conditions, activitySubTypeSQL("act")+" = "+args.bind(f.SubType))
	}
	if f.Days.From != "" {
		conditions = append(conditions, day+" >= "+args.bind(f.Days.From)+"::date")
	}
	if f.Days.To != "" {
		conditions = append(conditions, day+" <= "+args.bind(f.Days.To)+"::date")
	}
	return conditions, join
}

// effortSelection says which efforts a reader takes. What every reader shares
// is in segmentEffortsSQL; the fields are the intended differences.
type effortSelection struct {
	// segments names the segments as a condition that follows se.segment_id.
	// Empty means the segment $1.
	segments string
	// rider is the SQL for the id of the one person whose efforts are read.
	// Empty means everyone. The ranks among one's own efforts need nobody
	// else's: which recording stands for an outing and which copy of a
	// traversal counts is decided among the efforts of one person.
	rider string
	// columns are those the reader needs besides the ones of segmentEffortsSQL,
	// and joins the further tables they come from.
	columns, joins string
	// condition limits what counts, for example effortEligibleSQL. It applies
	// after the recording that stands for an outing is chosen, so no other
	// device moves up. Empty means that every effort may count.
	condition string
	// copies names the columns that keep the stored copies of a traversal apart:
	// it counts once for each of their values. Empty means once on the segment.
	copies string
	// withHeld also counts efforts publicly that wait for a check against a new
	// zone (effortNotHeldSQL).
	withHeld bool
}

func (sel effortSelection) conditionSQL() string {
	return "(" + cmp.Or(sel.condition, "true") + ") IS TRUE"
}

// copiesSQL keeps the copies that meet the condition apart from the others, so
// that one of them is kept (effortCountsSQL).
func (sel effortSelection) copiesSQL() string {
	if sel.copies == "" {
		return sel.conditionSQL()
	}
	return sel.copies + ", " + sel.conditionSQL()
}

func (sel effortSelection) countsSQL() string {
	return sel.conditionSQL() + " AND " + effortCountsSQL(sel.copiesSQL())
}

// countsPerKindSQL holds for the efforts that would count if copies also named
// kind, a text. It uses the windows of countsSQL, so it needs no further sort.
func (sel effortSelection) countsPerKindSQL(kind string) string {
	return sel.conditionSQL() + ` AND counting.in_segments IS TRUE AND ` + chosenRecordingSQL + `
		AND (` + kind + ` = ANY (array_agg(` + kind + `) OVER (
			` + effortCopiesSQL(sel.copiesSQL()) + ` ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
		))) IS NOT TRUE`
}

// segmentEffortsSQL selects the current efforts of one or several segments for
// everything that ranks, offers or counts them. Its columns are those a ranking
// consists of (personPlacesSQL), is_reverse and, for each effort,
// whether it counts and whether others may see it. The columns and conditions of
// a reader can use the efforts as se, their activities as act, the segment as s,
// their versions as sv, the reference version as ref_sv and the live group
// membership as current_gv. The reference version comes before the efforts, so
// that it is looked up once for a segment and not for each of them.
func segmentEffortsSQL(sel effortSelection) string {
	public := effortCountsPubliclySQL("se", "act")
	if !sel.withHeld {
		public += " AND " + effortNotHeldSQL("se")
	}
	columns := ""
	if sel.columns != "" {
		columns = ",\n\t\t       " + sel.columns
	}
	rider := ""
	if sel.rider != "" {
		rider = " AND se.user_id = " + sel.rider
	}
	return `
		SELECT se.id, se.segment_id, se.user_id, se.started_at, se.elapsed_time_s,
		       ` + leaderboardGroupSQL + ` AS equivalence_group_id,
		       se.leaderboard_sport_type,
		       ` + effectiveEffortDirectionSQL("se", "sv", "ref_sv") + ` AS leaderboard_direction,
		       ` + effectiveEffortIsReverseSQL("se", "sv", "ref_sv") + ` AS is_reverse,
		       ` + public + ` AS counts_publicly,
		       ` + sel.countsSQL() + ` AS counts` + columns + `
		FROM segments s` + referenceSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "ref_sv", "id, reversed") + `
		JOIN segment_efforts se ON se.segment_id = s.id
		JOIN segment_versions sv ON sv.id = se.segment_version_id
		JOIN activities act ON act.id = se.activity_id
		` + currentLeaderboardGroupJoin("se.segment_version_id", "current_gv") + effortCountingJoin + sel.joins + `
		WHERE se.segment_id ` + cmp.Or(sel.segments, "= $1") + ` AND se.superseded_at IS NULL` + rider
}

// effortOrderSQL is the order on a leaderboard. Of equal times, the earlier ride
// comes first.
const effortOrderSQL = `elapsed_time_s, started_at, id`

// What tells the rankings in a query apart (personPlacesSQL).
const (
	// sportRankingSQL is for the efforts of one segment that share their places
	// across the comparison groups in the query: a leaderboard, which selects
	// one group or asks for all of them.
	sportRankingSQL = "leaderboard_sport_type, leaderboard_direction"
	// courseRankingSQL gives each segment and comparison group its own places,
	// for readers of several segments.
	courseRankingSQL = "segment_id, equivalence_group_id, " + sportRankingSQL
)

// personPlacesSQL adds the places of the rankings to the efforts of a query with
// the columns counts, counts_publicly, user_id and those of ranking and
// effortOrderSQL. ranking is sportRankingSQL or courseRankingSQL. Only efforts
// that count are left.
//
// Each person has one place, for their fastest effort that everyone may see.
// place is set on that effort alone, participants is the number of people and
// best_time_s the time on the first place. own_rank covers all efforts of one
// rider and own_best_time_s is the fastest of them: they see their own best time
// even if others do not see the effort.
//
// Ranking takes a single pass. If the places were joined to the efforts, the
// planner would misjudge the size and take minutes for a large segment.
func personPlacesSQL(efforts, ranking string) string {
	return `
		SELECT *,
		       CASE WHEN is_entry THEN ROW_NUMBER() OVER (
		           PARTITION BY ` + ranking + `, is_entry
		           ORDER BY ` + effortOrderSQL + `
		       ) END AS place,
		       COUNT(*) FILTER (WHERE is_entry) OVER (PARTITION BY ` + ranking + `) AS participants,
		       MIN(elapsed_time_s) FILTER (WHERE is_entry) OVER (PARTITION BY ` + ranking + `) AS best_time_s
		FROM (
			SELECT *,
			       ROW_NUMBER() OVER by_person AS own_rank,
			       FIRST_VALUE(elapsed_time_s) OVER by_person AS own_best_time_s,
			       counts_publicly AND COUNT(*) FILTER (WHERE counts_publicly) OVER by_person = 1 AS is_entry
			FROM (` + efforts + `
			) efforts
			WHERE counts
			WINDOW by_person AS (
				PARTITION BY ` + ranking + `, user_id
				ORDER BY ` + effortOrderSQL + ` ROWS UNBOUNDED PRECEDING
			)
		) efforts_of_people`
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
