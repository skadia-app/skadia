package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Active effort queries share the same columns through gear_name. History
// includes version and supersession fields in a different order.
func scanSegmentEffort(row pgx.Row, e *model.SegmentEffort, extra ...any) error {
	fields := make([]any, 0, 26+len(extra))
	fields = append(fields,
		&e.ID, &e.SegmentID, &e.SegmentVersionID, &e.ActivityID,
		&e.UserID, &e.StartedAt, &e.ElapsedTimeS,
		&e.IsReverse, &e.SportType, &e.SubType,
		&e.IsIndoor, &e.IsVirtual, &e.IsElectric,
		&e.GearID,
		&e.AvgPowerW, &e.AvgHeartRate, &e.AvgSpeedMs,
		&e.RankOverall, &e.IsPersonalBest, &e.PersonalRank, &e.IsSegmentRecord,
		&e.InLeaderboard, &e.CreatedAt,
		&e.SegmentName, &e.DisplayName, &e.GearName,
	)
	return row.Scan(append(fields, extra...)...)
}

// rideOnKeptSegmentSQL leaves out a rider's efforts on segments that went with
// somebody else's deleted account. They stay stored for when it is restored.
func rideOnKeptSegmentSQL(efforts, segments string) string {
	return "(" + segments + ".created_by = " + efforts + ".user_id OR " + accesssql.SegmentKeptSQL(segments) + ")"
}

// GetActivitySegmentEfforts lists the current efforts of an activity of the
// user, each traversal once, or fails with ErrActivityNotFound. The ranks are
// those among the user's own efforts in the ranking of each effort, private
// ones included; the place among everyone is not part of it
// (GetActivitySegmentComparison). is_reverse is relative to each segment's
// reference version, surface and difficulty are those of the version the time
// belongs to. An effort on a segment the user no longer sees is marked and
// comes without them.
func (db *DB) GetActivitySegmentEfforts(ctx context.Context, userID, activityID string) ([]model.SegmentEffort, error) {
	var efforts []model.SegmentEffort
	err := db.readRankings(ctx, userID, activityID, func(ctx context.Context, tx pgx.Tx, segments riddenSegments) error {
		rows, err := tx.Query(ctx, activityEffortsSQL(), activityID, userID, segments.visible)
		if err != nil {
			return err
		}
		efforts, err = collectEffortRows(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get activity segment efforts: %w", err)
	}
	return efforts, nil
}

// GetActivitySegmentComparison compares the efforts of an activity of the user
// with everyone else, or fails with ErrActivityNotFound. Each row belongs to an
// effort of GetActivitySegmentEfforts by its id. Efforts on private segments
// and on segments the user does not see have none, nor have those in a ranking
// in which the user stands alone.
func (db *DB) GetActivitySegmentComparison(ctx context.Context, userID, activityID string) ([]model.SegmentEffortComparison, error) {
	comparisons := []model.SegmentEffortComparison{}
	err := db.readRankings(ctx, userID, activityID, func(ctx context.Context, tx pgx.Tx, segments riddenSegments) error {
		if len(segments.shared) == 0 {
			return nil
		}
		rows, err := tx.Query(ctx, activityComparisonSQL(), segments.shared, userID, activityID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c model.SegmentEffortComparison
			if err := rows.Scan(&c.EffortID, &c.Place, &c.ParticipantCount, &c.BestTimeS); err != nil {
				return fmt.Errorf("scan comparison: %w", err)
			}
			comparisons = append(comparisons, c)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("get activity segment comparison: %w", err)
	}
	return comparisons, nil
}

// GetActivitySegmentEffortHistory returns the match history of an activity on a
// segment. Because each row names its own segment_version_id, is_reverse stays
// relative to that stored version rather than the segment's reference version.
func (db *DB) GetActivitySegmentEffortHistory(ctx context.Context, activityID, segmentID string) ([]model.SegmentEffort, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT se.id, se.segment_id, se.segment_version_id, sv.version_number, se.activity_id,
		       se.user_id, se.started_at, se.elapsed_time_s,
		       se.is_reverse, se.sport_type, se.sub_type,
		       COALESCE(a.is_indoor, false) AS is_indoor,
		       COALESCE(a.is_virtual, false) AS is_virtual,
		       COALESCE(a.is_electric, false) AS is_electric,
		       se.gear_id,
		       se.avg_power_w, se.avg_heart_rate, se.avg_speed_ms,
		       se.rank_overall, se.is_personal_best, se.personal_rank, se.is_segment_record,
		       se.in_leaderboard, se.created_at,
		       se.superseded_by_effort_id, se.superseded_at, se.superseded_reason,
		       se.superseded_by_recalculation_run_id, se.created_by_recalculation_run_id,
		       COALESCE(se.leaderboard_equivalence_group_id::text, '') AS leaderboard_equivalence_group_id,
		       s.name AS segment_name,
		       NULL::text AS display_name,
		       g.name AS gear_name
		FROM segment_efforts se
		JOIN segment_versions sv ON sv.id = se.segment_version_id
		JOIN segments s ON s.id = se.segment_id
		JOIN activities a ON a.id = se.activity_id
		LEFT JOIN gear g ON g.id = se.gear_id AND g.user_id = se.user_id
		WHERE se.activity_id = $1
		  AND se.segment_id = $2
		  AND `+rideOnKeptSegmentSQL("se", "s")+`
		ORDER BY se.started_at ASC, se.created_at ASC, se.id ASC`, activityID, segmentID)
	if err != nil {
		return nil, fmt.Errorf("get activity segment effort history: %w", err)
	}
	defer rows.Close()

	var efforts []model.SegmentEffort
	for rows.Next() {
		var e model.SegmentEffort
		if err := rows.Scan(
			&e.ID, &e.SegmentID, &e.SegmentVersionID, &e.VersionNumber, &e.ActivityID,
			&e.UserID, &e.StartedAt, &e.ElapsedTimeS,
			&e.IsReverse, &e.SportType, &e.SubType,
			&e.IsIndoor, &e.IsVirtual, &e.IsElectric,
			&e.GearID,
			&e.AvgPowerW, &e.AvgHeartRate, &e.AvgSpeedMs,
			&e.RankOverall, &e.IsPersonalBest, &e.PersonalRank, &e.IsSegmentRecord,
			&e.InLeaderboard, &e.CreatedAt,
			&e.SupersededByEffortID, &e.SupersededAt, &e.SupersededReason,
			&e.SupersededByRecalculationRunID, &e.CreatedByRecalculationRunID,
			&e.LeaderboardEquivalenceGroupID,
			&e.SegmentName, &e.DisplayName, &e.GearName,
		); err != nil {
			return nil, fmt.Errorf("scan segment effort history: %w", err)
		}
		efforts = append(efforts, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get activity segment effort history: %w", err)
	}
	if efforts == nil {
		efforts = []model.SegmentEffort{}
	}
	return efforts, nil
}

// GetSegmentPerformances retrieves the efforts of a user on a segment that count.
// isReverse filters on the direction relative to the segment's reference version:
// nil = all directions, false = forward only, true = reverse only.
func (db *DB) GetSegmentPerformances(ctx context.Context, segmentID, userID string, isReverse *bool) ([]model.SegmentPerformance, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	effIsReverse := effectiveEffortIsReverseSQL("se", "sv", "ref_sv")
	args := []any{segmentID, userID}

	// The counting recording is chosen before direction conversion filters
	// apply, because two recordings of an outing could match different versions.
	matchesSQL := "true"
	partitionSQL := ""
	if isReverse != nil {
		args = append(args, *isReverse)
		matchesSQL = fmt.Sprintf("(%s = $%d) IS TRUE", effIsReverse, len(args))
		partitionSQL = matchesSQL
	}

	query := `
	WITH ranked AS (
	SELECT
		se.id,
		se.activity_id,
		se.elapsed_time_s,
		a.moving_time_s,
		a.started_at,
		a.sport_type,
		a.sub_type,
		se.leaderboard_sport_type,
		COALESCE(current_gv.group_id = ref_gv.group_id, false) AS comparable,
		` + activityTitleSQL + ` AS title,
		` + effIsReverse + ` AS is_reverse,
		aga.gear_id,
		g.name AS gear_name,
		g.type AS gear_type,
		a.timezone,
		` + effortCountsSQL(partitionSQL) + ` AS counts,
		` + matchesSQL + ` AS matches
	FROM segment_efforts se
	JOIN segments s ON s.id = se.segment_id
	JOIN segment_versions sv ON sv.id = se.segment_version_id
	` + referenceSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "ref_sv", "id, reversed") + `
	` + currentLeaderboardGroupJoin("sv.id", "current_gv") + currentLeaderboardGroupJoin("ref_sv.id", "ref_gv") + `
	JOIN activities a ON se.activity_id = a.id` + effortCountingJoin + `
	LEFT JOIN activity_gear_assignments aga ON aga.activity_id = a.id AND aga.role_key = 'primary' AND aga.user_id = a.user_id
	LEFT JOIN gear g ON g.id = aga.gear_id AND g.user_id = a.user_id
	WHERE se.segment_id = $1
	  AND a.user_id = $2
	  AND se.superseded_at IS NULL
	)
	SELECT id, activity_id, elapsed_time_s, moving_time_s, started_at,
	       sport_type, sub_type, leaderboard_sport_type, comparable, title, is_reverse,
	       gear_id, gear_name, gear_type, timezone
	FROM ranked
	WHERE counts AND matches
	ORDER BY started_at DESC`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get segment performances: %w", err)
	}
	defer rows.Close()

	var performances []model.SegmentPerformance
	for rows.Next() {
		var perf model.SegmentPerformance
		if err := rows.Scan(&perf.SegmentEffortID, &perf.ActivityID, &perf.ElapsedTimeS,
			&perf.MovingTimeS, &perf.StartedAt, &perf.SportType, &perf.SubType,
			&perf.LeaderboardSportType, &perf.Comparable, &perf.Title, &perf.IsReverse,
			&perf.GearID, &perf.GearName, &perf.GearType, &perf.Timezone); err != nil {
			return nil, fmt.Errorf("scan performance: %w", err)
		}
		performances = append(performances, perf)
	}

	if performances == nil {
		performances = []model.SegmentPerformance{}
	}

	return performances, rows.Err()
}

// GetUserSegmentPRs returns the three fastest efforts of the user in each
// ranking on the segments they see, private efforts included, ordered by the
// name of the segment. is_reverse is relative to each segment's reference
// version.
func (db *DB) GetUserSegmentPRs(ctx context.Context, userID string) ([]model.SegmentEffort, error) {
	efforts := []model.SegmentEffort{}
	err := db.readRankings(ctx, userID, "", func(ctx context.Context, tx pgx.Tx, segments riddenSegments) error {
		if len(segments.visible) == 0 {
			return nil
		}
		rows, err := tx.Query(ctx, ownBestEffortsSQL(), segments.visible, userID)
		if err != nil {
			return err
		}
		efforts, err = collectEffortRows(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get user segment prs: %w", err)
	}
	return efforts, nil
}

// GlobalTopSegmentEffort is an entry among the first places of a ranking.
// AthleteCount is the number of people in that ranking, like
// ParticipantCount: clients that read only the older field show the place and
// the number of the same ranking.
type GlobalTopSegmentEffort struct {
	model.SegmentEffort
	AthleteCount int `json:"athlete_count"`
}

// GetUserGlobalTopSegmentEfforts returns the entries of the user among the
// first ten places of the rankings on the segments they see, private segments
// and rankings with nobody else left out. Each ranking has one row at most,
// ordered by place and the name of the segment. is_reverse is relative to each
// segment's reference version.
func (db *DB) GetUserGlobalTopSegmentEfforts(ctx context.Context, userID string) ([]GlobalTopSegmentEffort, error) {
	efforts := []GlobalTopSegmentEffort{}
	err := db.readRankings(ctx, userID, "", func(ctx context.Context, tx pgx.Tx, segments riddenSegments) error {
		if len(segments.shared) == 0 {
			return nil
		}
		rows, err := tx.Query(ctx, topPlacesSQL(), segments.shared, userID)
		if err != nil {
			return err
		}
		rankings, err := collectEffortRows(rows)
		for _, e := range rankings {
			efforts = append(efforts, GlobalTopSegmentEffort{SegmentEffort: e, AthleteCount: *e.ParticipantCount})
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get user global top segment efforts: %w", err)
	}
	return efforts, nil
}
