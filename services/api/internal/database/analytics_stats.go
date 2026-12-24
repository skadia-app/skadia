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
}

// GetLifetimeStats returns aggregated lifetime statistics for a user. A
// multisport activity counts once.
func (db *DB) GetLifetimeStats(ctx context.Context, userID string, filter OutingFilter) (*LifetimeStats, error) {
	const totals = `
		SELECT
			COUNT(*)                                          AS total_activities,
			COALESCE(SUM(net_distance_m), 0)                  AS total_distance_m,
			COALESCE(SUM(net_elevation_gain_m), 0)            AS total_elevation_m,
			COALESCE(SUM(net_elevation_loss_m), 0)            AS total_elevation_loss_m,
			COALESCE(SUM(moving_time_s), 0)::bigint           AS total_moving_time_s,
			COALESCE(SUM(elapsed_time_s), 0)::bigint          AS total_elapsed_time_s,
			COALESCE(SUM(total_calories), 0)::bigint          AS total_calories,
			COUNT(DISTINCT %s)                                AS active_days,
			COALESCE(SUM(lift_count), 0)::bigint              AS lift_ride_count,
			COALESCE(SUM(lift_ascent_m), 0)                   AS lift_ascent_m,
			COALESCE(SUM(lift_descent_m), 0)                  AS lift_descent_m,
			COALESCE(SUM(lift_distance_m), 0)                 AS lift_distance_m
		FROM outings`

	var s LifetimeStats
	err := db.withKnownZones(ctx, userID, filter, func(filter OutingFilter) error {
		query := "WITH " + CountedOutingsSQL(CountingTotals, filter) + fmt.Sprintf(totals, activityLocalDateSQL(""))
		return db.Pool.QueryRow(ctx, query, filter.QueryArgs(userID)...).Scan(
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
		)
	})
	if err != nil {
		return nil, fmt.Errorf("get lifetime stats: %w", err)
	}

	countryQuery := `
		WITH ` + CountedOutingsSQL(CountingPlaces, filter) + `
		SELECT COUNT(DISTINCT vc.country_code)
		FROM units u
		CROSS JOIN LATERAL unnest(u.visited_country_codes) AS vc(country_code)`
	if err := db.Pool.QueryRow(ctx, countryQuery, filter.QueryArgs(userID)...).Scan(&s.Countries); err != nil {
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
	value := "COALESCE(SUM(net_distance_m), 0) / 1000.0"
	switch metric {
	case "elevation":
		value = "COALESCE(SUM(net_elevation_gain_m), 0)"
	case "descent":
		value = "COALESCE(SUM(net_elevation_loss_m), 0)"
	}

	var values []float64
	err := db.withKnownZones(ctx, userID, filter, func(filter OutingFilter) error {
		rows, err := db.Pool.Query(ctx, `
			WITH `+CountedOutingsSQL(CountingTotals, filter)+`
			SELECT `+value+` AS value
			FROM outings
			GROUP BY `+activityLocalDateSQL("")+`
			ORDER BY value DESC`, filter.QueryArgs(userID)...)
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

	// Build the query with window function for percentage.
	query := `
		WITH ` + CountedOutingsSQL(CountingTotals, filter) + `
		SELECT
			` + labelExpr + `            AS label,
			` + countExpr + `            AS count,
			` + valueExpr + `::float8    AS value,
			ROUND(
				((` + valueExpr + ` * 100.0) /
				NULLIF(SUM(` + valueExpr + `) OVER (), 0))::numeric,
				2
			)                            AS percentage
		FROM ` + from + `
		GROUP BY 1
		ORDER BY value DESC`

	rows, err := db.Pool.Query(ctx, query, filter.QueryArgs(userID)...)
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
		WITH ` + CountedOutingsSQL(CountingTotals, OutingFilter{}) + `
		SELECT
			EXTRACT(YEAR FROM started_at)::int      AS year,
			EXTRACT(MONTH FROM started_at)::int     AS month,
			COUNT(*)                                AS activities,
			COALESCE(SUM(distance_m), 0)            AS distance_m,
			COALESCE(SUM(elevation_gain_m), 0)      AS elevation_m,
			COALESCE(SUM(moving_time_s), 0)::bigint AS duration_s
		FROM outings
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
	var days []time.Time
	err := db.withKnownZones(ctx, userID, OutingFilter{}, func(filter OutingFilter) error {
		rows, err := db.Pool.Query(ctx, `
			WITH `+CountedOutingsSQL(CountingTotals, filter)+`
			SELECT DISTINCT `+activityLocalDateSQL("")+` AS day
			FROM outings
			ORDER BY day`, filter.QueryArgs(userID)...)
		if err != nil {
			return err
		}
		days, err = pgx.CollectRows(rows, pgx.RowTo[time.Time])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get active days: %w", err)
	}
	return days, nil
}
