package database

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetSegmentPerformances lists the times of a user on a segment, private ones
// and those outside the rankings included, the latest activity first. The times
// of the chosen course have the ranks among the user's own times. It reads with
// the rights of the caller and only what belongs to the user.
func (db *DB) GetSegmentPerformances(ctx context.Context, q model.SegmentPerformanceQuery) ([]model.SegmentPerformance, error) {
	if err := checkEffortFilter(&q.SegmentEffortFilter, ""); err != nil {
		return nil, err
	}
	switch q.Scope {
	case "", "sport_overall":
	case "equivalence_group":
		if _, err := db.resolveSegmentLeaderboardGroup(ctx, q.SegmentID, q.Scope, "", q.LeaderboardEquivalenceGroupID); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: unsupported scope for own times", ErrSegmentValidation)
	}
	var performances []model.SegmentPerformance
	err := pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		cal, err := ReadOutingCalendar(ctx, tx, q.UserID)
		if err != nil {
			return fmt.Errorf("read time zones: %w", err)
		}
		query, args := performancesSQL(q, cal)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		performances, err = collectPerformances(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get segment performances: %w", err)
	}
	return performances, nil
}

// performanceColumns are the columns of performancesSQL besides the ranks.
const performanceColumns = `id, user_id, activity_id, started_at, elapsed_time_s, avg_power_w, avg_heart_rate,
			       leaderboard_sport_type, is_reverse, comparable, ranked, activity_started_at, timezone,
			       moving_time_s, sport_type, sub_type, filter_sub_type, is_electric, title, copy, shown_id`

// performancesSQL shows each traversal once in each sport. Two versions can
// store the same traversal in opposite directions, so its copies are told apart
// by the direction that is shown. The copy of the chosen course comes first, then
// one that may have a place on a leaderboard, then the oldest. Only times that
// are both have a rank. The other copies follow as rows of their own, for
// collectPerformances.
func performancesSQL(q model.SegmentPerformanceQuery, cal OutingCalendar) (string, []any) {
	args := segmentQueryArgs{q.SegmentID}
	knownZone := cal.zoneSQL(args.bind)
	filters, filterJoin := effortFilterSQL(q.SegmentEffortFilter, localDateSQL("act.started_at", knownZone("act.timezone")), &args)
	comparable := currentCourseSQL(leaderboardGroupSQL)
	switch q.Scope {
	case "equivalence_group":
		comparable = "COALESCE(" + leaderboardGroupSQL + " = " + args.bind(q.LeaderboardEquivalenceGroupID) + "::uuid, false)"
	case "sport_overall":
		comparable = "true"
	}
	efforts := segmentEffortsSQL(effortSelection{
		rider: args.bind(q.UserID),
		columns: `se.activity_id, se.avg_power_w, se.avg_heart_rate, se.created_at, counting.top_id,
		       ` + comparable + ` AS comparable,
		       (` + effortEligibleSQL("se") + `) IS TRUE AS ranked,
		       act.started_at AS activity_started_at, act.timezone, act.moving_time_s, act.sport_type, act.sub_type,
		       ` + activitySubTypeSQL("act") + ` AS filter_sub_type, ` + activityElectricSQL("act") + ` AS is_electric,
		       ` + ActivityDisplayTitleSQL("act") + ` AS title`,
		joins:     referenceGroupJoin() + filterJoin,
		condition: strings.Join(filters, " AND "),
		// Every copy is kept here and one of them chosen below.
		copies: "se.id",
	})
	return `
		WITH copies AS (
			SELECT *, ROW_NUMBER() OVER traversal AS copy, FIRST_VALUE(id) OVER traversal AS shown_id
			FROM (` + efforts + `
			) efforts
			WHERE counts
			WINDOW traversal AS (
				PARTITION BY top_id, started_at, elapsed_time_s, leaderboard_sport_type, is_reverse
				ORDER BY comparable DESC, ranked DESC, created_at, id
			)
		)
		SELECT r.id, r.activity_id, r.elapsed_time_s, r.moving_time_s, r.activity_started_at, r.started_at,
		       ` + localDateSQL("r.activity_started_at", knownZone("r.timezone")) + `::text,
		       r.sport_type, r.sub_type, r.is_electric, r.leaderboard_sport_type, r.comparable, r.ranked,
		       r.own_rank, r.own_best_time_s, r.title, r.is_reverse, r.avg_heart_rate, r.avg_power_w,
		       used_gear.gear_id, used_gear.gear_name, used_gear.gear_type, r.timezone,
		       r.filter_sub_type, r.copy = 1, r.shown_id
		FROM (
			SELECT ` + performanceColumns + `, own_rank, own_best_time_s
			FROM (` + personPlacesSQL(`
				SELECT * FROM copies WHERE copy = 1 AND comparable AND ranked`, sportRankingSQL) + `
			) places
			UNION ALL
			SELECT ` + performanceColumns + `, NULL, NULL
			FROM copies WHERE NOT (copy = 1 AND comparable AND ranked)
		) r` + effortGearJoinSQL("r") + `
		ORDER BY r.activity_started_at DESC, r.started_at DESC, r.id DESC`, args
}

// collectPerformances returns the rows that are shown and adds the other copies
// of each traversal to them.
func collectPerformances(rows pgx.Rows) ([]model.SegmentPerformance, error) {
	defer rows.Close()
	performances := []model.SegmentPerformance{}
	traits := map[string]model.SegmentPerformanceCopy{}
	others := map[string][]model.SegmentPerformanceCopy{}
	for rows.Next() {
		var perf model.SegmentPerformance
		var subType, shownID string
		var shown bool
		if err := rows.Scan(&perf.SegmentEffortID, &perf.ActivityID, &perf.ElapsedTimeS,
			&perf.MovingTimeS, &perf.StartedAt, &perf.TraversalStartedAt, &perf.Day,
			&perf.SportType, &perf.SubType, &perf.IsElectric, &perf.LeaderboardSportType, &perf.Comparable, &perf.Ranked,
			&perf.OwnRank, &perf.OwnBestTimeS, &perf.Title, &perf.IsReverse, &perf.AvgHeartRate, &perf.AvgPowerW,
			&perf.GearID, &perf.GearName, &perf.GearType, &perf.Timezone,
			&subType, &shown, &shownID); err != nil {
			return nil, fmt.Errorf("scan performance: %w", err)
		}
		stored := model.SegmentPerformanceCopy{SubType: subType, IsElectric: perf.IsElectric, GearID: perf.GearID, GearName: perf.GearName}
		if shown {
			performances = append(performances, perf)
			traits[shownID] = stored
		} else if !slices.ContainsFunc(others[shownID], stored.SameTraits) {
			others[shownID] = append(others[shownID], stored)
		}
	}
	for i := range performances {
		id := performances[i].SegmentEffortID
		performances[i].OtherCopies = slices.DeleteFunc(others[id], traits[id].SameTraits)
	}
	return performances, rows.Err()
}
