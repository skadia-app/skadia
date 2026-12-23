package database

import (
	"context"
	"fmt"
	"time"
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
}

// GetLifetimeStats returns aggregated lifetime statistics for a user.
// whereClause and args are the additional filter conditions (from BuildWhereClause),
// where placeholder numbering starts at startIdx=2 (since $1 is userID).
func (db *DB) GetLifetimeStats(ctx context.Context, userID string, whereClause string, args []any) (*LifetimeStats, error) {
	query := `
		SELECT
			COUNT(*)                                                   AS total_activities,
			COALESCE(SUM(GREATEST(0,
				COALESCE(distance_m, 0) -
				CASE WHEN exclude_lift_subtraction THEN 0
				     ELSE COALESCE(lift_distance_m, 0) END)), 0)       AS total_distance_m,
			COALESCE(SUM(GREATEST(0,
				COALESCE(elevation_gain_m, 0) -
				CASE WHEN exclude_lift_subtraction THEN 0
				     ELSE COALESCE(lift_ascent_m, 0) END)), 0)         AS total_elevation_m,
			COALESCE(SUM(GREATEST(0,
				COALESCE(elevation_loss_m, 0) -
				CASE WHEN exclude_lift_subtraction THEN 0
				     ELSE COALESCE(lift_descent_m, 0) END)), 0)        AS total_elevation_loss_m,
			COALESCE(SUM(moving_time_s), 0)                            AS total_moving_time_s,
			COALESCE(SUM(elapsed_time_s), 0)                           AS total_elapsed_time_s,
			COALESCE(SUM(total_calories), 0)                           AS total_calories,
			COUNT(DISTINCT ` + activityLocalDateSQL("a") + `) AS active_days,
			0::bigint                                                  AS countries,
			COALESCE(SUM(COALESCE(lift_count, 0)), 0)                  AS lift_ride_count,
			COALESCE(SUM(COALESCE(lift_ascent_m, 0)), 0)               AS lift_ascent_m,
			COALESCE(SUM(COALESCE(lift_descent_m, 0)), 0)              AS lift_descent_m,
			COALESCE(SUM(COALESCE(lift_distance_m, 0)), 0)             AS lift_distance_m
		FROM activities a
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(CountingTotals) + whereClause

	allArgs := append([]any{userID}, args...)
	var s LifetimeStats
	err := db.Pool.QueryRow(ctx, query, allArgs...).Scan(
		&s.TotalActivities,
		&s.TotalDistanceM,
		&s.TotalElevationM,
		&s.TotalElevationLossM,
		&s.TotalMovingTimeS,
		&s.TotalElapsedTimeS,
		&s.TotalCalories,
		&s.ActiveDays,
		&s.Countries,
		&s.LiftRideCount,
		&s.LiftAscentM,
		&s.LiftDescentM,
		&s.LiftDistanceM,
	)
	if err != nil {
		return nil, fmt.Errorf("get lifetime stats: %w", err)
	}

	countryQuery := `
		SELECT COUNT(DISTINCT vc.country_code)
		FROM activities a
		LEFT JOIN LATERAL unnest(
			CASE
				WHEN a.visited_country_codes <> '{}'::text[] THEN a.visited_country_codes
				ELSE ARRAY[NULL::text]
			END
		) AS vc(country_code) ON true
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(CountingPlaces) + whereClause
	if err := db.Pool.QueryRow(ctx, countryQuery, allArgs...).Scan(&s.Countries); err != nil {
		return nil, fmt.Errorf("get lifetime countries: %w", err)
	}
	return &s, nil
}

// GetEddingtonData returns per-day aggregated values sorted descending for
// Eddington number calculation.
// metric: "km" returns net distance, "elevation" returns net ascent, and
// "descent" returns net descent.
func (db *DB) GetEddingtonData(ctx context.Context, userID string, metric string, whereClause string, args []any) ([]float64, error) {
	// Use whitelisted metric to avoid injection.
	var aggExpr string
	switch metric {
	case "elevation":
		// Per-row floor before SUM so a single bad row cannot produce a negative day total.
		aggExpr = `COALESCE(SUM(GREATEST(0,
				COALESCE(elevation_gain_m, 0) -
				CASE WHEN exclude_lift_subtraction THEN 0
				     ELSE COALESCE(lift_ascent_m, 0) END)), 0)`
	case "descent":
		// Per-row floor before SUM so a single bad row cannot produce a negative day total.
		aggExpr = `COALESCE(SUM(GREATEST(0,
				COALESCE(elevation_loss_m, 0) -
				CASE WHEN exclude_lift_subtraction THEN 0
				     ELSE COALESCE(lift_descent_m, 0) END)), 0)`
	default:
		// default: km — per-row floor before SUM, then convert to km.
		aggExpr = `COALESCE(SUM(GREATEST(0,
				COALESCE(distance_m, 0) -
				CASE WHEN exclude_lift_subtraction THEN 0
				     ELSE COALESCE(lift_distance_m, 0) END)), 0) / 1000.0`
	}

	query := `
		SELECT ` + aggExpr + ` AS value
		FROM activities a
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(CountingTotals) + whereClause + `
		GROUP BY ` + activityLocalDateSQL("a") + `
		ORDER BY value DESC`

	allArgs := append([]any{userID}, args...)
	rows, err := db.Pool.Query(ctx, query, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("get eddington data: %w", err)
	}
	defer rows.Close()

	var values []float64
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan eddington data: %w", err)
		}
		values = append(values, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get eddington data: %w", err)
	}
	if values == nil {
		values = []float64{}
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
func (db *DB) GetDistribution(ctx context.Context, userID string, distType string, metric string, whereClause string, args []any) ([]DistributionRow, error) {
	netDistanceExpr := `GREATEST(0,
		COALESCE(a.distance_m, 0) -
		CASE WHEN a.exclude_lift_subtraction THEN 0
		     ELSE COALESCE(a.lift_distance_m, 0) END)`
	netAscentExpr := `GREATEST(0,
		COALESCE(a.elevation_gain_m, 0) -
		CASE WHEN a.exclude_lift_subtraction THEN 0
		     ELSE COALESCE(a.lift_ascent_m, 0) END)`
	netDescentExpr := `GREATEST(0,
		COALESCE(a.elevation_loss_m, 0) -
		CASE WHEN a.exclude_lift_subtraction THEN 0
		     ELSE COALESCE(a.lift_descent_m, 0) END)`

	// Whitelist metric to avoid injection.
	var valueExpr string
	switch metric {
	case "distance_m":
		valueExpr = "COALESCE(SUM(" + netDistanceExpr + "), 0)"
	case "elevation_gain_m":
		valueExpr = "COALESCE(SUM(" + netAscentExpr + "), 0)"
	case "elevation_loss_m":
		valueExpr = "COALESCE(SUM(" + netDescentExpr + "), 0)"
	case "moving_time_s":
		valueExpr = "COALESCE(SUM(a.moving_time_s), 0)"
	default:
		// "count"
		valueExpr = "COUNT(*)"
	}

	var labelExpr, groupBy, joinClause string
	switch distType {
	case "country":
		labelExpr = "COALESCE(vc.country_code, 'Unknown')"
		groupBy = "COALESCE(vc.country_code, 'Unknown')"
		joinClause = `LEFT JOIN LATERAL unnest(
			CASE
				WHEN a.visited_country_codes <> '{}'::text[] THEN a.visited_country_codes
				ELSE ARRAY[NULL::text]
			END
		) AS vc(country_code) ON true`
	case "gear":
		labelExpr = "COALESCE(g.name, 'No Gear')"
		groupBy = "COALESCE(g.name, 'No Gear')"
		// Join via assignment table (primary role).
		joinClause = `LEFT JOIN activity_gear_assignments aga ON aga.activity_id = a.id AND aga.role_key = 'primary'
		LEFT JOIN gear g ON g.id = aga.gear_id AND g.user_id = a.user_id`
	case "distance_bucket":
		labelExpr = `CASE
			WHEN ` + netDistanceExpr + ` = 0 THEN 'No distance'
			WHEN ` + netDistanceExpr + ` < 5000    THEN '<5 km'
			WHEN ` + netDistanceExpr + ` < 10000   THEN '5–10 km'
			WHEN ` + netDistanceExpr + ` < 20000   THEN '10–20 km'
			WHEN ` + netDistanceExpr + ` < 50000   THEN '20–50 km'
			WHEN ` + netDistanceExpr + ` < 100000  THEN '50–100 km'
			ELSE '100+ km'
		END`
		groupBy = labelExpr
	default:
		// "sport"
		labelExpr = "COALESCE(a.sport_type, 'unknown')"
		groupBy = "COALESCE(a.sport_type, 'unknown')"
	}

	// Build the query with window function for percentage.
	query := `
		SELECT
			` + labelExpr + `            AS label,
			COUNT(*)                     AS count,
			` + valueExpr + `            AS value,
			ROUND(
				((` + valueExpr + ` * 100.0) /
				NULLIF(SUM(` + valueExpr + `) OVER (), 0))::numeric,
				2
			)                            AS percentage
		FROM activities a
		` + joinClause + `
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(CountingTotals) + whereClause + `
		GROUP BY ` + groupBy + `
		ORDER BY value DESC`

	allArgs := append([]any{userID}, args...)
	rows, err := db.Pool.Query(ctx, query, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("get distribution (%s/%s): %w", distType, metric, err)
	}
	defer rows.Close()

	var result []DistributionRow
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
	if result == nil {
		result = []DistributionRow{}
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
	query := `
		SELECT
			EXTRACT(YEAR FROM started_at)::int   AS year,
			EXTRACT(MONTH FROM started_at)::int  AS month,
			COUNT(*)                             AS activities,
			COALESCE(SUM(distance_m), 0)        AS distance_m,
			COALESCE(SUM(elevation_gain_m), 0)  AS elevation_m,
			COALESCE(SUM(moving_time_s), 0)     AS duration_s
		FROM activities a
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(CountingTotals) + `
		GROUP BY year, month
		ORDER BY year DESC, month`

	rows, err := db.Pool.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("get yearly overview: %w", err)
	}
	defer rows.Close()

	var result []YearlyOverviewRow
	for rows.Next() {
		var r YearlyOverviewRow
		if err := rows.Scan(&r.Year, &r.Month, &r.Activities, &r.DistanceM, &r.ElevationM, &r.DurationS); err != nil {
			return nil, fmt.Errorf("scan yearly overview: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get yearly overview: %w", err)
	}
	if result == nil {
		result = []YearlyOverviewRow{}
	}
	return result, nil
}

// GetActiveDays returns all distinct active dates for a user, sorted ascending.
// Used for streak calculation.
func (db *DB) GetActiveDays(ctx context.Context, userID string) ([]time.Time, error) {
	query := `
		SELECT DISTINCT ` + activityLocalDateSQL("a") + ` AS day
		FROM activities a
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(CountingTotals) + `
		ORDER BY day`

	rows, err := db.Pool.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("get active days: %w", err)
	}
	defer rows.Close()

	var days []time.Time
	for rows.Next() {
		var d time.Time
		if err := rows.Scan(&d); err != nil {
			return nil, fmt.Errorf("scan active day: %w", err)
		}
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get active days: %w", err)
	}
	if days == nil {
		days = []time.Time{}
	}
	return days, nil
}
