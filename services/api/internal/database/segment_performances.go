package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetSegmentPerformances lists the times of a user on a segment, private ones
// and those outside the rankings included, the latest activity first. It reads
// with the rights of the caller and only the efforts of the user.
func (db *DB) GetSegmentPerformances(ctx context.Context, q model.SegmentPerformanceQuery) ([]model.SegmentPerformance, error) {
	performances := []model.SegmentPerformance{}
	query, args := performancesSQL(q)
	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get segment performances: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		perf, err := scanPerformance(rows)
		if err != nil {
			return nil, err
		}
		performances = append(performances, perf)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get segment performances: %w", err)
	}
	return performances, nil
}

// performancesSQL shows each traversal once in each sport. Two versions can
// store the same traversal in opposite directions, so its copies are told apart
// by the direction that is shown. The copy of today's course comes first, then
// one that may have a place on a leaderboard, then the oldest.
func performancesSQL(q model.SegmentPerformanceQuery) (string, []any) {
	args := segmentQueryArgs{q.SegmentID}
	efforts := segmentEffortsSQL(effortSelection{
		rider: args.bind(q.UserID),
		columns: `se.activity_id, se.created_at, counting.top_id,
		       ` + currentCourseSQL(leaderboardGroupSQL) + ` AS comparable,
		       (` + effortEligibleSQL("se") + `) IS TRUE AS ranked,
		       act.started_at AS activity_started_at, act.timezone, act.moving_time_s, act.sport_type, act.sub_type,
		       ` + ActivityDisplayTitleSQL("act") + ` AS title`,
		joins:     referenceGroupJoin(),
		condition: strings.Join(effortFilterSQL(q.SegmentEffortFilter, "", &args), " AND "),
		// Every copy is kept here and one of them chosen below.
		copies: "se.id",
	})
	return `
		SELECT r.id, r.activity_id, r.elapsed_time_s, r.moving_time_s, r.activity_started_at,
		       r.sport_type, r.sub_type, r.leaderboard_sport_type, r.comparable, r.title, r.is_reverse,
		       aga.gear_id, g.name, g.type, r.timezone
		FROM (
			SELECT *, ROW_NUMBER() OVER (
			           PARTITION BY top_id, started_at, elapsed_time_s, leaderboard_sport_type, is_reverse
			           ORDER BY comparable DESC, ranked DESC, created_at, id
			       ) AS copy
			FROM (` + efforts + `
			) efforts
			WHERE counts
		) r
		LEFT JOIN activity_gear_assignments aga ON aga.activity_id = r.activity_id AND aga.role_key = 'primary' AND aga.user_id = r.user_id
		LEFT JOIN gear g ON g.id = aga.gear_id AND g.user_id = r.user_id
		WHERE r.copy = 1
		ORDER BY r.activity_started_at DESC, r.started_at DESC, r.id DESC`, args
}

func scanPerformance(row pgx.Row) (model.SegmentPerformance, error) {
	var perf model.SegmentPerformance
	if err := row.Scan(&perf.SegmentEffortID, &perf.ActivityID, &perf.ElapsedTimeS,
		&perf.MovingTimeS, &perf.StartedAt, &perf.SportType, &perf.SubType,
		&perf.LeaderboardSportType, &perf.Comparable, &perf.Title, &perf.IsReverse,
		&perf.GearID, &perf.GearName, &perf.GearType, &perf.Timezone); err != nil {
		return perf, fmt.Errorf("scan performance: %w", err)
	}
	return perf, nil
}
