package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// YearProgressionRow holds a single month/year data point for year-on-year comparison.
type YearProgressionRow struct {
	Year  int
	Month int
	Value float64
}

// TrainingVolumeRow holds volume data aggregated by period and sport type.
type TrainingVolumeRow struct {
	Period    time.Time
	SportType string
	Value     float64
}

// ZoneDistributionRow holds time-in-zone data aggregated by period and zone index.
type ZoneDistributionRow struct {
	Period       time.Time
	ZoneIndex    int
	TotalSeconds int64
}

// PersonalRecord holds a single personal record entry.
type PersonalRecord struct {
	Type       string  `json:"type"`
	Value      float64 `json:"value"`
	Unit       string  `json:"unit"`
	ActivityID string  `json:"activity_id"`
	Date       string  `json:"date"`
	Trend      string  `json:"trend"` // "up"|"down"|"same"
}

// safeMetricColumn maps user-supplied metric strings to safe SQL column names.
// Returns an empty string if the metric is unknown.
func safeMetricColumn(metric string) string {
	switch metric {
	case "distance_m":
		return "distance_m"
	case "elevation_gain_m":
		return "elevation_gain_m"
	case "elevation_loss_m":
		return "elevation_loss_m"
	case "moving_time_s":
		return "moving_time_s"
	case "tss":
		return "tss"
	case "total_calories":
		return "total_calories"
	case "count":
		return "count"
	default:
		return "distance_m"
	}
}

// metricCountingArea returns the area in which activities count for a sum of
// the given column.
func metricCountingArea(column string) CountingArea {
	if column == "tss" {
		return CountingLoad
	}
	return CountingTotals
}

// safeGranularity maps user-supplied granularity strings to safe SQL DATE_TRUNC values.
func safeGranularity(granularity string) string {
	switch granularity {
	case "week":
		return "week"
	case "month":
		return "month"
	case "year":
		return "year"
	case "day":
		return "day"
	default:
		return "week"
	}
}

// GetYearProgression returns monthly aggregated metric values per year for year-on-year comparison.
// startIdx is the starting placeholder index (e.g. 2 if $1 is already used for userID).
// The WHERE clause is appended directly after the fixed user_id condition.
func (db *DB) GetYearProgression(ctx context.Context, userID string, metric string, whereClause string, args []any) ([]YearProgressionRow, error) {
	col := safeMetricColumn(metric)

	var aggExpr string
	if col == "count" {
		aggExpr = "COUNT(*)"
	} else {
		aggExpr = "COALESCE(SUM(" + col + "), 0)"
	}

	query := `
		SELECT
			EXTRACT(YEAR FROM started_at)::int  AS year,
			EXTRACT(MONTH FROM started_at)::int AS month,
			` + aggExpr + `                     AS value
		FROM activities a
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(metricCountingArea(col)) + whereClause + `
		GROUP BY year, month
		ORDER BY year, month`

	allArgs := append([]any{userID}, args...)
	rows, err := db.Pool.Query(ctx, query, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("get year progression: %w", err)
	}
	defer rows.Close()

	var result []YearProgressionRow
	for rows.Next() {
		var r YearProgressionRow
		if err := rows.Scan(&r.Year, &r.Month, &r.Value); err != nil {
			return nil, fmt.Errorf("scan year progression: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get year progression: %w", err)
	}
	if result == nil {
		result = []YearProgressionRow{}
	}
	return result, nil
}

// GetTrainingVolume returns aggregated metric per period and sport type.
// granularity: "week"|"month"|"year"|"day"
// metric: "distance_m"|"elevation_gain_m"|"moving_time_s"|"tss"|"total_calories"|"count"
// startIdx is the starting placeholder for args (after $1=userID).
func (db *DB) GetTrainingVolume(ctx context.Context, userID string, granularity string, metric string, whereClause string, args []any) ([]TrainingVolumeRow, error) {
	col := safeMetricColumn(metric)
	gran := safeGranularity(granularity)

	var aggExpr string
	if col == "count" {
		aggExpr = "COUNT(*)"
	} else {
		aggExpr = "COALESCE(SUM(" + col + "), 0)"
	}

	query := `
		SELECT
			DATE_TRUNC('` + gran + `', started_at) AS period,
			COALESCE(sport_type, 'unknown')          AS sport_type,
			` + aggExpr + `                           AS value
		FROM activities a
		WHERE a.user_id = $1
		  AND ` + CountedActivitySQL(metricCountingArea(col)) + whereClause + `
		GROUP BY period, sport_type
		ORDER BY period, sport_type`

	allArgs := append([]any{userID}, args...)
	rows, err := db.Pool.Query(ctx, query, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("get training volume: %w", err)
	}
	defer rows.Close()

	var result []TrainingVolumeRow
	for rows.Next() {
		var r TrainingVolumeRow
		if err := rows.Scan(&r.Period, &r.SportType, &r.Value); err != nil {
			return nil, fmt.Errorf("scan training volume: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get training volume: %w", err)
	}
	if result == nil {
		result = []TrainingVolumeRow{}
	}
	return result, nil
}

// GetZoneDistribution returns time-in-zone totals aggregated by period and zone index.
// zoneType: "hr"|"power"|"cadence"
// granularity: "week"|"month"|"year"|"day"
func (db *DB) GetZoneDistribution(ctx context.Context, userID string, zoneType string, granularity string, whereClause string, args []any) ([]ZoneDistributionRow, error) {
	// Validate zoneType to prevent injection.
	safeZoneType := "hr"
	switch zoneType {
	case "hr", "power", "cadence":
		safeZoneType = zoneType
	}
	gran := safeGranularity(granularity)

	// $1=userID, $2=zoneType; filter args start at $3.
	// But whereClause already uses the caller's startIdx offset.
	// We prepend userID and zoneType, so filter args follow.
	query := `
		SELECT
			DATE_TRUNC('` + gran + `', a.started_at) AS period,
			tz.zone_index,
			SUM(tz.seconds)::bigint                  AS total_seconds
		FROM activity_time_in_zone tz
		JOIN activities a ON a.id = tz.activity_id
		WHERE a.user_id = $1
		  AND tz.zone_type = $2
		  AND ` + CountedActivitySQL(CountingTotals) + whereClause + `
		GROUP BY period, tz.zone_index
		ORDER BY period, tz.zone_index`

	allArgs := append([]any{userID, safeZoneType}, args...)
	rows, err := db.Pool.Query(ctx, query, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("get zone distribution: %w", err)
	}
	defer rows.Close()

	var result []ZoneDistributionRow
	for rows.Next() {
		var r ZoneDistributionRow
		if err := rows.Scan(&r.Period, &r.ZoneIndex, &r.TotalSeconds); err != nil {
			return nil, fmt.Errorf("scan zone distribution: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get zone distribution: %w", err)
	}
	if result == nil {
		result = []ZoneDistributionRow{}
	}
	return result, nil
}

// GetPersonalRecords returns the best activity of the user for each metric, of
// the activities that count in records. The earlier one wins a tie. The trend
// compares the best of the last 90 days with that of the 90 days before.
func (db *DB) GetPersonalRecords(ctx context.Context, userID string) ([]PersonalRecord, error) {
	now := time.Now()
	recent, before := now.AddDate(0, 0, -90), now.AddDate(0, 0, -180)
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT ON (m.position) m.type, m.value, m.unit, a.id::text, a.started_at,
		       COALESCE(MAX(m.value) FILTER (WHERE a.started_at >= $2 AND a.started_at < $3) OVER metric, 0),
		       COALESCE(MAX(m.value) FILTER (WHERE a.started_at >= $4 AND a.started_at < $2) OVER metric, 0)
		FROM activities a
		CROSS JOIN LATERAL (VALUES
		    (1, 'max_distance', 'm', a.distance_m::float8),
		    (2, 'max_elevation', 'm', a.elevation_gain_m::float8),
		    (3, 'fastest_pace', 'm/s', CASE WHEN a.distance_m >= 10000 THEN a.avg_speed_ms::float8 END),
		    (4, 'max_avg_power', 'W', a.avg_power_w::float8)
		) AS m(position, type, unit, value)
		WHERE a.user_id = $1
		  AND `+countedActivitiesOfUserSQL(CountingRecords, "$1")+`
		  AND m.value > 0
		WINDOW metric AS (PARTITION BY m.position)
		ORDER BY m.position, m.value DESC, a.started_at, a.id`,
		userID, recent, now, before)
	if err != nil {
		return nil, fmt.Errorf("get personal records: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r PersonalRecord, err error) {
		var date time.Time
		var current, previous float64
		if err := row.Scan(&r.Type, &r.Value, &r.Unit, &r.ActivityID, &date, &current, &previous); err != nil {
			return r, err
		}
		r.Date = date.Format(time.DateOnly)
		r.Trend = trendStr(current, previous)
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("get personal records: %w", err)
	}
	return records, nil
}

func trendStr(current, previous float64) string {
	switch {
	case current > previous:
		return "up"
	case current < previous && previous > 0:
		return "down"
	default:
		return "same"
	}
}

// YearProgressionRollingRow holds a single date/value pair for the rolling-window endpoint.
type YearProgressionRollingRow struct {
	Year  int
	Date  time.Time
	Value float64
}

// GetYearProgressionRolling returns rolling-window aggregated metric values for each
// day (or week) in the requested span, grouped by year for multi-year overlay charts.
//
// periodDays is the width of the rolling window (1–365).
// granularity must be "day" or "week" — any other value falls back to "day".
// whereClause / filterArgs are produced by AnalyticsFilter.BuildWhereClause(2) and are
// applied once to the recordings the span can reach. Only activities that count are summed.
// fromDate / toDate define the outer generate_series span.
func (db *DB) GetYearProgressionRolling(
	ctx context.Context,
	userID string,
	metric string,
	periodDays int,
	granularity string,
	whereClause string,
	filterArgs []any,
	fromDate, toDate time.Time,
) ([]YearProgressionRollingRow, error) {
	col := safeMetricColumn(metric)

	var step string
	switch granularity {
	case "week":
		step = "1 week"
	default:
		step = "1 day"
	}

	// $1 is the user and $2..$N the filter args, already offset by
	// BuildWhereClause(2). The generate_series bounds follow them.
	fromIdx := len(filterArgs) + 2
	toIdx := fromIdx + 1

	// The recordings are selected once instead of per date: the visibility
	// condition would otherwise run for every recording on every date. With
	// 8000 activities, six years of days and a 365-day window that took 21 s
	// instead of 2 s.
	query := fmt.Sprintf(`
		WITH counted AS MATERIALIZED (
			SELECT a.started_at, a.%[1]s AS value
			FROM activities a
			WHERE a.user_id = $1
			  AND %[2]s
			  %[3]s
			  AND a.started_at >= $%[4]d::date - INTERVAL '%[6]d days'
			  AND a.started_at < $%[5]d::date
		)
		SELECT
			EXTRACT(YEAR FROM d)::int AS year,
			d::date                   AS date,
			(
				SELECT COALESCE(SUM(c.value), 0)
				FROM counted c
				WHERE c.started_at >= d - INTERVAL '%[6]d days'
				  AND c.started_at < d
			) AS value
		FROM generate_series($%[4]d::date, $%[5]d::date, '%[7]s'::interval) AS d
		ORDER BY year, date`,
		col, CountedActivitySQL(metricCountingArea(col)), whereClause, fromIdx, toIdx, periodDays, step,
	)

	allArgs := make([]any, 0, 2+len(filterArgs))
	allArgs = append(allArgs, userID)
	allArgs = append(allArgs, filterArgs...)
	allArgs = append(allArgs, fromDate, toDate)

	rows, err := db.Pool.Query(ctx, query, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("get year progression rolling: %w", err)
	}
	defer rows.Close()

	var result []YearProgressionRollingRow
	for rows.Next() {
		var row YearProgressionRollingRow
		if err := rows.Scan(&row.Year, &row.Date, &row.Value); err != nil {
			return nil, fmt.Errorf("scan year progression rolling: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get year progression rolling rows: %w", err)
	}
	if result == nil {
		result = []YearProgressionRollingRow{}
	}
	return result, nil
}
