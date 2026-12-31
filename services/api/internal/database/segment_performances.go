package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetSegmentPerformances lists the times of a user on a segment, private ones
// and those outside the rankings included, the latest activity first. The times
// of today's course have the ranks among the user's own times. It reads with
// the rights of the caller and only what belongs to the user.
func (db *DB) GetSegmentPerformances(ctx context.Context, q model.SegmentPerformanceQuery) ([]model.SegmentPerformance, error) {
	performances := []model.SegmentPerformance{}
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
		defer rows.Close()
		for rows.Next() {
			perf, err := scanPerformance(rows)
			if err != nil {
				return err
			}
			performances = append(performances, perf)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("get segment performances: %w", err)
	}
	return performances, nil
}

// performanceColumns are the columns of performancesSQL besides the ranks.
const performanceColumns = `id, user_id, activity_id, started_at, elapsed_time_s, avg_power_w, avg_heart_rate,
			       leaderboard_sport_type, is_reverse, comparable, ranked, activity_started_at, timezone,
			       moving_time_s, sport_type, sub_type, is_electric, title`

// performancesSQL shows each traversal once in each sport. Two versions can
// store the same traversal in opposite directions, so its copies are told apart
// by the direction that is shown. The copy of today's course comes first, then
// one that may have a place on a leaderboard, then the oldest. Only times that
// are both have a rank.
func performancesSQL(q model.SegmentPerformanceQuery, cal OutingCalendar) (string, []any) {
	args := segmentQueryArgs{q.SegmentID}
	knownZone := cal.zoneSQL(args.bind)
	efforts := segmentEffortsSQL(effortSelection{
		rider: args.bind(q.UserID),
		columns: `se.activity_id, se.avg_power_w, se.avg_heart_rate, se.created_at, counting.top_id,
		       ` + currentCourseSQL(leaderboardGroupSQL) + ` AS comparable,
		       (` + effortEligibleSQL("se") + `) IS TRUE AS ranked,
		       act.started_at AS activity_started_at, act.timezone, act.moving_time_s, act.sport_type, act.sub_type,
		       ` + activityElectricSQL("act") + ` AS is_electric,
		       ` + ActivityDisplayTitleSQL("act") + ` AS title`,
		joins:     referenceGroupJoin(),
		condition: strings.Join(effortFilterSQL(q.SegmentEffortFilter, localDateSQL("act.started_at", knownZone("act.timezone")), &args), " AND "),
		// Every copy is kept here and one of them chosen below.
		copies: "se.id",
	})
	return `
		WITH shown AS (
			SELECT * FROM (
				SELECT *, ROW_NUMBER() OVER (
				           PARTITION BY top_id, started_at, elapsed_time_s, leaderboard_sport_type, is_reverse
				           ORDER BY comparable DESC, ranked DESC, created_at, id
				       ) AS copy
				FROM (` + efforts + `
				) efforts
				WHERE counts
			) copies
			WHERE copy = 1
		)
		SELECT r.id, r.activity_id, r.elapsed_time_s, r.moving_time_s, r.activity_started_at, r.started_at,
		       ` + localDateSQL("r.activity_started_at", knownZone("r.timezone")) + `::text,
		       r.sport_type, r.sub_type, r.is_electric, r.leaderboard_sport_type, r.comparable, r.ranked,
		       r.own_rank, r.own_best_time_s, r.title, r.is_reverse, r.avg_heart_rate, r.avg_power_w,
		       aga.gear_id, g.name, g.type, r.timezone
		FROM (
			SELECT ` + performanceColumns + `, own_rank, own_best_time_s
			FROM (` + personPlacesSQL(`
				SELECT * FROM shown WHERE comparable AND ranked`, sportRankingSQL) + `
			) places
			UNION ALL
			SELECT ` + performanceColumns + `, NULL, NULL
			FROM shown WHERE NOT (comparable AND ranked)
		) r
		LEFT JOIN activity_gear_assignments aga ON aga.activity_id = r.activity_id AND aga.role_key = 'primary' AND aga.user_id = r.user_id
		LEFT JOIN gear g ON g.id = aga.gear_id AND g.user_id = r.user_id
		ORDER BY r.activity_started_at DESC, r.started_at DESC, r.id DESC`, args
}

func scanPerformance(row pgx.Row) (model.SegmentPerformance, error) {
	var perf model.SegmentPerformance
	if err := row.Scan(&perf.SegmentEffortID, &perf.ActivityID, &perf.ElapsedTimeS,
		&perf.MovingTimeS, &perf.StartedAt, &perf.TraversalStartedAt, &perf.Day,
		&perf.SportType, &perf.SubType, &perf.IsElectric, &perf.LeaderboardSportType, &perf.Comparable, &perf.Ranked,
		&perf.OwnRank, &perf.OwnBestTimeS, &perf.Title, &perf.IsReverse, &perf.AvgHeartRate, &perf.AvgPowerW,
		&perf.GearID, &perf.GearName, &perf.GearType, &perf.Timezone); err != nil {
		return perf, fmt.Errorf("scan performance: %w", err)
	}
	return perf, nil
}
