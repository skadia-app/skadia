package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// LifetimeStats holds aggregated lifetime statistics for a user.
type LifetimeStats struct {
	TotalActivities int64 `json:"total_activities"`
	// TotalDistanceM, TotalElevationM, and TotalElevationLossM are net of lift
	// distance/ascent/descent unless an activity explicitly opts out.
	TotalDistanceM      float64 `json:"total_distance_m"`
	TotalElevationM     float64 `json:"total_elevation_m"`
	TotalElevationLossM float64 `json:"total_elevation_loss_m"`
	TotalMovingTimeS    int64   `json:"total_moving_time_s"`
	TotalElapsedTimeS   int64   `json:"total_elapsed_time_s"`
	TotalCalories       int64   `json:"total_calories"`
	ActiveDays          int64   `json:"active_days"`
	Countries           int64   `json:"countries"`
	LiftRideCount       int64   `json:"lift_ride_count"`
	LiftAscentM         float64 `json:"lift_ascent_m"`
	LiftDescentM        float64 `json:"lift_descent_m"`
	LiftDistanceM       float64 `json:"lift_distance_m"`
	// LiftsDeducted tells which totals leave out lift rides. The sums of the
	// lifts do not: they also have the lifts of activities that opt out.
	LiftsDeducted LiftsDeducted `json:"lifts_deducted"`
}

// LiftsDeducted tells for each total whether lift rides made it smaller than
// the recorded values.
type LiftsDeducted struct {
	Distance bool `json:"distance"`
	Ascent   bool `json:"ascent"`
	Descent  bool `json:"descent"`
}

// LifetimeStatsSnapshot holds lifetime statistics, unfiltered active days, and
// the account's current calendar day read from a single consistent snapshot.
type LifetimeStatsSnapshot struct {
	Stats      *LifetimeStats
	ActiveDays []time.Time
	Today      time.Time
}

// StreakSnapshot holds all active days and the account's current calendar day
// read from a single consistent snapshot.
type StreakSnapshot struct {
	ActiveDays []time.Time
	Today      time.Time
}

// GetLifetimeStats returns aggregated lifetime statistics for a user. A
// multisport activity counts once, but on every day on which a part of it began.
func (db *DB) GetLifetimeStats(ctx context.Context, userID string, filter OutingFilter) (*LifetimeStats, error) {
	var stats *LifetimeStats
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		var err error
		stats, err = getLifetimeStatsTx(ctx, tx, accountID, cal.Apply(filter))
		return err
	}); err != nil {
		return nil, err
	}
	return stats, nil
}

// GetLifetimeStatsWithStreak returns filtered lifetime statistics alongside
// unfiltered active days and the account's current day in one REPEATABLE READ /
// READ ONLY request transaction.
func (db *DB) GetLifetimeStatsWithStreak(ctx context.Context, userID string, filter OutingFilter) (*LifetimeStatsSnapshot, error) {
	now := time.Now()
	var snap LifetimeStatsSnapshot
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		stats, err := getLifetimeStatsTx(ctx, tx, accountID, cal.Apply(filter))
		if err != nil {
			return err
		}
		days, err := getActiveDaysTx(ctx, tx, accountID, cal.Apply(OutingFilter{}))
		if err != nil {
			return err
		}
		profile, err := readRequestAccountProfile(ctx, tx)
		if err != nil {
			return err
		}
		today := CalendarDay(now.In(profile.Location))
		snap = LifetimeStatsSnapshot{
			Stats:      stats,
			ActiveDays: days,
			Today:      today,
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &snap, nil
}

func getLifetimeStatsTx(ctx context.Context, tx pgx.Tx, accountID string, filter OutingFilter) (*LifetimeStats, error) {
	const totals = `
		SELECT
			COUNT(*)                                          AS total_activities,
			COALESCE(SUM(net_distance_m), 0)                  AS total_distance_m,
			COALESCE(SUM(net_elevation_gain_m), 0)            AS total_elevation_m,
			COALESCE(SUM(net_elevation_loss_m), 0)            AS total_elevation_loss_m,
			COALESCE(SUM(moving_time_s), 0)::bigint           AS total_moving_time_s,
			COALESCE(SUM(elapsed_time_s), 0)::bigint          AS total_elapsed_time_s,
			COALESCE(SUM(total_calories), 0)::bigint          AS total_calories,
			(SELECT COUNT(*) FROM days)                       AS active_days,
			COALESCE(SUM(lift_count), 0)::bigint              AS lift_ride_count,
			COALESCE(SUM(lift_ascent_m), 0)                   AS lift_ascent_m,
			COALESCE(SUM(lift_descent_m), 0)                  AS lift_descent_m,
			COALESCE(SUM(lift_distance_m), 0)                 AS lift_distance_m,
			COALESCE(bool_or(net_distance_m < distance_m), false),
			COALESCE(bool_or(net_elevation_gain_m < elevation_gain_m), false),
			COALESCE(bool_or(net_elevation_loss_m < elevation_loss_m), false)
		FROM outings`

	var s LifetimeStats
	query := "WITH " + CountedOutingsSQL(CountingTotals, filter) + outingDaysSQL() + totals
	err := tx.QueryRow(ctx, query, filter.QueryArgs(accountID)...).Scan(
		&s.TotalActivities,
		&s.TotalDistanceM,
		&s.TotalElevationM,
		&s.TotalElevationLossM,
		&s.TotalMovingTimeS,
		&s.TotalElapsedTimeS,
		&s.TotalCalories,
		&s.ActiveDays,
		&s.LiftRideCount,
		&s.LiftAscentM,
		&s.LiftDescentM,
		&s.LiftDistanceM,
		&s.LiftsDeducted.Distance,
		&s.LiftsDeducted.Ascent,
		&s.LiftsDeducted.Descent,
	)
	if err != nil {
		return nil, fmt.Errorf("get lifetime stats: %w", err)
	}

	countryQuery := `
		WITH ` + CountedOutingsSQL(CountingPlaces, filter) + `
		SELECT COUNT(DISTINCT vc.country_code)
		FROM units u
		CROSS JOIN LATERAL unnest(u.visited_country_codes) AS vc(country_code)`
	if err := tx.QueryRow(ctx, countryQuery, filter.QueryArgs(accountID)...).Scan(&s.Countries); err != nil {
		return nil, fmt.Errorf("get lifetime countries: %w", err)
	}
	return &s, nil
}

// GetEddingtonData returns per-day aggregated values sorted descending for
// Eddington number calculation.
// metric: "km" returns net distance, "elevation" returns net ascent, and
// "descent" returns net descent.
func (db *DB) GetEddingtonData(ctx context.Context, userID string, metric string, filter OutingFilter) ([]float64, error) {
	// Use whitelisted metric to avoid injection.
	value := "net_distance_m / 1000.0"
	switch metric {
	case "elevation":
		value = "net_elevation_gain_m"
	case "descent":
		value = "net_elevation_loss_m"
	}

	var values []float64
	err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		known := cal.Apply(filter)
		rows, err := tx.Query(ctx, `
				WITH `+CountedOutingsSQL(CountingTotals, known)+outingDaysSQL()+`
				SELECT `+value+` AS value
				FROM days
				ORDER BY value DESC`, known.QueryArgs(accountID)...)
		if err != nil {
			return err
		}
		values, err = pgx.CollectRows(rows, pgx.RowTo[float64])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get eddington data: %w", err)
	}
	return values, nil
}

// DistributionRow holds a single row in a distribution result set.
type DistributionRow struct {
	Label      string  `json:"label"`
	Count      int64   `json:"count"`
	Value      float64 `json:"value"`
	Percentage float64 `json:"percentage"`
}

// GetDistribution returns activity distribution by sport, country, gear, or distance bucket.
// distType: "sport"|"country"|"gear"|"distance_bucket"
// metric: "count"|"distance_m"|"elevation_gain_m"|"elevation_loss_m"|"moving_time_s"
//
// Distance buckets sort outings. The others group their units, so an outing
// counts once in every sport, country and gear it has. Transitions are left out
// by sport and by gear (OutingFilter.UnitWithSportSQL).
func (db *DB) GetDistribution(ctx context.Context, userID string, distType string, metric string, filter OutingFilter) ([]DistributionRow, error) {
	countExpr, from := "COUNT(DISTINCT u.outing_id)", "units u"
	var labelExpr string
	switch distType {
	case "country":
		labelExpr = "COALESCE(vc.country_code, 'Unknown')"
		from += `
		LEFT JOIN LATERAL unnest(u.visited_country_codes) AS vc(country_code) ON true`
	case "gear":
		labelExpr = "COALESCE(g.name, 'No Gear')"
		from += `
		LEFT JOIN gear g ON g.id = ` + UnitGearSQL("u.id", "u.outing_id") + ` AND g.user_id = $1
		WHERE ` + filter.UnitWithSportSQL()
	case "distance_bucket":
		countExpr, from = "COUNT(*)", "outings u"
		labelExpr = `CASE
			WHEN u.net_distance_m = 0      THEN 'No distance'
			WHEN u.net_distance_m < 5000   THEN '<5 km'
			WHEN u.net_distance_m < 10000  THEN '5–10 km'
			WHEN u.net_distance_m < 20000  THEN '10–20 km'
			WHEN u.net_distance_m < 50000  THEN '20–50 km'
			WHEN u.net_distance_m < 100000 THEN '50–100 km'
			ELSE '100+ km'
		END`
	default:
		// "sport"
		labelExpr = "u.sport_type"
		from += " WHERE " + filter.UnitWithSportSQL()
	}

	// Whitelist metric to avoid injection.
	valueExpr := countExpr
	switch metric {
	case "distance_m", "elevation_gain_m", "elevation_loss_m":
		valueExpr = "COALESCE(SUM(u.net_" + metric + "), 0)"
	case "moving_time_s":
		valueExpr = "COALESCE(SUM(u.moving_time_s), 0)"
	}

	var result []DistributionRow
	read := func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		filter := cal.Apply(filter)
		// Build the query with window function for percentage.
		query := `
		WITH ` + CountedOutingsSQL(CountingTotals, filter) + `
		SELECT
			` + labelExpr + `            AS label,
			` + countExpr + `            AS count,
			` + valueExpr + `::float8    AS value,
			COALESCE(ROUND(
				((` + valueExpr + ` * 100.0) /
				NULLIF(SUM(` + valueExpr + `) OVER (), 0))::numeric,
				2
			), 0)                        AS percentage
		FROM ` + from + `
		GROUP BY 1
		ORDER BY value DESC`

		var err error
		result, err = queryDistribution(ctx, tx, query, filter.QueryArgs(accountID), distType, metric)
		return err
	}
	// Only the existing gear-name reader uses the service pool.
	var err error
	if distType == "gear" {
		err = pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
			cal, err := ReadOutingCalendar(ctx, tx, userID)
			if err != nil {
				return err
			}
			return read(tx, userID, cal)
		})
	} else {
		err = db.withOutingSnapshot(ctx, userID, read)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

func queryDistribution(ctx context.Context, q Querier, query string, args []any, distType, metric string) ([]DistributionRow, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get distribution (%s/%s): %w", distType, metric, err)
	}
	defer rows.Close()

	result := []DistributionRow{}
	for rows.Next() {
		var row DistributionRow
		if err := rows.Scan(&row.Label, &row.Count, &row.Value, &row.Percentage); err != nil {
			return nil, fmt.Errorf("scan distribution: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get distribution: %w", err)
	}
	return result, nil
}

// YearlyOverviewRow holds aggregated activity data per year/month.
type YearlyOverviewRow struct {
	Year       int     `json:"year"`
	Month      int     `json:"month"`
	Activities int64   `json:"count"`
	DistanceM  float64 `json:"distance_m"`
	ElevationM float64 `json:"elevation_m"`
	DurationS  int64   `json:"duration_s"`
}

// GetYearlyOverview returns per-year/month aggregated activity data for the user.
// No additional filters — always covers all data.
func (db *DB) GetYearlyOverview(ctx context.Context, userID string) ([]YearlyOverviewRow, error) {
	var result []YearlyOverviewRow
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		filter := cal.Apply(OutingFilter{})
		query := `
		WITH ` + CountedOutingsSQL(CountingTotals, filter) + `
		SELECT
			EXTRACT(YEAR FROM outing_day)::int      AS year,
			EXTRACT(MONTH FROM outing_day)::int     AS month,
			COUNT(*)                                AS activities,
			COALESCE(SUM(distance_m), 0)            AS distance_m,
			COALESCE(SUM(elevation_gain_m), 0)      AS elevation_m,
			COALESCE(SUM(moving_time_s), 0)::bigint AS duration_s
		FROM outings
		GROUP BY year, month
		ORDER BY year DESC, month`

		rows, err := tx.Query(ctx, query, filter.QueryArgs(accountID)...)
		if err != nil {
			return err
		}
		defer rows.Close()

		result = []YearlyOverviewRow{}
		for rows.Next() {
			var r YearlyOverviewRow
			if err := rows.Scan(&r.Year, &r.Month, &r.Activities, &r.DistanceM, &r.ElevationM, &r.DurationS); err != nil {
				return fmt.Errorf("scan yearly overview: %w", err)
			}
			result = append(result, r)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("get yearly overview: %w", err)
	}
	return result, nil
}

// GetActiveDays returns all distinct active dates for a user, sorted ascending.
// Used for streak calculation.
func (db *DB) GetActiveDays(ctx context.Context, userID string) ([]time.Time, error) {
	var days []time.Time
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		var err error
		days, err = getActiveDaysTx(ctx, tx, accountID, cal.Apply(OutingFilter{}))
		return err
	}); err != nil {
		return nil, err
	}
	return days, nil
}

// GetStreakSnapshot returns all distinct active dates and the account's current
// calendar day in a single REPEATABLE READ / READ ONLY request transaction.
func (db *DB) GetStreakSnapshot(ctx context.Context, userID string) (*StreakSnapshot, error) {
	now := time.Now()
	var snap StreakSnapshot
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		days, err := getActiveDaysTx(ctx, tx, accountID, cal.Apply(OutingFilter{}))
		if err != nil {
			return err
		}
		profile, err := readRequestAccountProfile(ctx, tx)
		if err != nil {
			return err
		}
		today := CalendarDay(now.In(profile.Location))
		snap = StreakSnapshot{
			ActiveDays: days,
			Today:      today,
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &snap, nil
}

func getActiveDaysTx(ctx context.Context, tx pgx.Tx, accountID string, known OutingFilter) ([]time.Time, error) {
	rows, err := tx.Query(ctx, `WITH `+CountedOutingsSQL(CountingTotals, known)+outingDaysSQL()+`
 SELECT day FROM days ORDER BY day`, known.QueryArgs(accountID)...)
	if err != nil {
		return nil, fmt.Errorf("get active days: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[time.Time])
}
