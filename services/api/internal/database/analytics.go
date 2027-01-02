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

// TrainingVolumeRow holds the volume of one period.
type TrainingVolumeRow struct {
	Period time.Time
	// Total is the sum over the outings. BySport adds up their units by sport,
	// without the transitions of a multisport activity (OutingFilter.UnitWithSportSQL), so it
	// can be less for times. For the number of outings it can be more: one counts for each of
	// its sports.
	Total   float64
	BySport map[string]float64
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

// GetYearProgression returns the metric per month for year-on-year comparison.
// An outing belongs to the month in which it began.
func (db *DB) GetYearProgression(ctx context.Context, userID string, metric string, filter OutingFilter) ([]YearProgressionRow, error) {
	col := safeMetricColumn(metric)
	var result []YearProgressionRow
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		filter := cal.Apply(filter)
		query := `
		WITH ` + CountedOutingsSQL(metricCountingArea(col), filter) + `
		SELECT
			EXTRACT(YEAR FROM outing_day)::int  AS year,
			EXTRACT(MONTH FROM outing_day)::int AS month,
			` + metricSumSQL(col, "COUNT(*)") + ` AS value
		FROM outings
		GROUP BY year, month
		ORDER BY year, month`

		rows, err := tx.Query(ctx, query, filter.QueryArgs(accountID)...)
		if err != nil {
			return err
		}
		defer rows.Close()

		result = []YearProgressionRow{}
		for rows.Next() {
			var r YearProgressionRow
			if err := rows.Scan(&r.Year, &r.Month, &r.Value); err != nil {
				return fmt.Errorf("scan year progression: %w", err)
			}
			result = append(result, r)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("get year progression: %w", err)
	}
	return result, nil
}

// GetTrainingVolume returns the metric per period, in total and by sport.
// granularity: "week"|"month"|"year"|"day"
// metric: "distance_m"|"elevation_gain_m"|"moving_time_s"|"tss"|"total_calories"|"count"
func (db *DB) GetTrainingVolume(ctx context.Context, userID string, granularity string, metric string, filter OutingFilter) ([]TrainingVolumeRow, error) {
	col := safeMetricColumn(metric)
	periodSQL := OutingPeriodSQL(granularity)

	// The row of the total comes first in its period.
	var result []TrainingVolumeRow
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		filter := cal.Apply(filter)
		query := `
		WITH ` + CountedOutingsSQL(metricCountingArea(col), filter) + `
		SELECT ` + periodSQL + ` AS period, NULL AS sport_type,
		       ` + metricSumSQL(col, "COUNT(*)") + ` AS value
		FROM outings
		GROUP BY period
		UNION ALL
		SELECT ` + periodSQL + ` AS period, u.sport_type,
		       ` + metricSumSQL(col, "COUNT(DISTINCT u.outing_id)") + ` AS value
		FROM units u
		WHERE ` + filter.UnitWithSportSQL() + `
		GROUP BY period, sport_type
		ORDER BY period, sport_type NULLS FIRST`

		rows, err := tx.Query(ctx, query, filter.QueryArgs(accountID)...)
		if err != nil {
			return err
		}
		result = []TrainingVolumeRow{}
		var period time.Time
		var sportType *string
		var value float64
		_, err = pgx.ForEachRow(rows, []any{&period, &sportType, &value}, func() error {
			if sportType == nil {
				result = append(result, TrainingVolumeRow{Period: period, Total: value, BySport: map[string]float64{}})
				return nil
			}
			result[len(result)-1].BySport[*sportType] = value
			return nil
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("get training volume: %w", err)
	}
	return result, nil
}

// wholeActivityZoneSQL returns the condition on the alias of a row in
// activity_time_in_zone under which it counts in the time of the whole activity.
// A device stores the same time for the activity, for each lap and for each
// segment lap, so only the rows of the activity count. A trim or split cannot
// divide them; they keep counting in full. Some recordings have zones for their
// laps only. The laps together stand in for the activity as long as it shows all
// of them, which it no longer does after a trim or split. A reader sums the
// seconds of a zone over these rows.
func wholeActivityZoneSQL(z string) string {
	return `(` + z + `.lap_id IS NULL AND ` + z + `.segment_lap_id IS NULL
		OR ` + z + `.lap_id IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM public.activity_time_in_zone w
			WHERE w.activity_id = ` + z + `.activity_id AND w.zone_type = ` + z + `.zone_type
			  AND w.lap_id IS NULL AND w.segment_lap_id IS NULL)
		AND NOT ` + WindowEditedSQL(z+`.activity_id`) + `)`
}

// GetZoneDistribution returns time-in-zone totals aggregated by period and zone index.
// zoneType: "hr"|"power"|"cadence"
// granularity: "week"|"month"|"year"|"day"
func (db *DB) GetZoneDistribution(ctx context.Context, userID string, zoneType string, granularity string, filter OutingFilter) ([]ZoneDistributionRow, error) {
	// Validate zoneType to prevent injection.
	safeZoneType := "hr"
	switch zoneType {
	case "hr", "power", "cadence":
		safeZoneType = zoneType
	}
	periodSQL := OutingPeriodSQL(granularity)

	var result []ZoneDistributionRow
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		filter := cal.Apply(filter)
		query := fmt.Sprintf(`
		WITH %s
		SELECT
			%s AS period,
			tz.zone_index,
			SUM(tz.seconds)::bigint               AS total_seconds
		FROM units u
		JOIN activity_time_in_zone tz ON tz.activity_id = u.id
		WHERE tz.zone_type = $%d AND %s
		GROUP BY period, tz.zone_index
		ORDER BY period, tz.zone_index`,
			CountedOutingsSQL(CountingTotals, filter), periodSQL, filter.nextArg(), wholeActivityZoneSQL("tz"))

		rows, err := tx.Query(ctx, query, filter.QueryArgs(accountID, safeZoneType)...)
		if err != nil {
			return err
		}
		defer rows.Close()

		result = []ZoneDistributionRow{}
		for rows.Next() {
			var r ZoneDistributionRow
			if err := rows.Scan(&r.Period, &r.ZoneIndex, &r.TotalSeconds); err != nil {
				return fmt.Errorf("scan zone distribution: %w", err)
			}
			result = append(result, r)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("get zone distribution: %w", err)
	}
	return result, nil
}

// GetPersonalRecords returns the best activity of the user for each metric, of
// the activities that count in records. The legs of a multisport activity compete
// instead of the whole. The earlier one wins a tie. The trend compares the best of
// the last 90 days with that of the 90 days before.
func (db *DB) GetPersonalRecords(ctx context.Context, userID string) ([]PersonalRecord, error) {
	now := time.Now()
	recent, before := now.AddDate(0, 0, -90), now.AddDate(0, 0, -180)
	var records []PersonalRecord
	if err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		rows, err := tx.Query(ctx, `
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
			  AND `+countedUnitsOfUserSQL(CountingRecords, "$1")+`
			  AND m.value > 0
			WINDOW metric AS (PARTITION BY m.position)
			ORDER BY m.position, m.value DESC, a.started_at, a.id`,
			accountID, recent, now, before)
		if err != nil {
			return err
		}
		collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r PersonalRecord, err error) {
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
			return err
		}
		if collected == nil {
			collected = []PersonalRecord{}
		}
		records = collected
		return nil
	}); err != nil {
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
// fromDate / toDate define the outer generate_series span.
func (db *DB) GetYearProgressionRolling(
	ctx context.Context,
	userID string,
	metric string,
	periodDays int,
	granularity string,
	filter OutingFilter,
	fromDate, toDate time.Time,
) ([]YearProgressionRollingRow, error) {
	col := safeMetricColumn(metric)

	step := 1
	if granularity == "week" {
		step = 7
	}

	// The window runs over one sum per day, also for days without an outing, and
	// ends with the day before the date.
	var result []YearProgressionRollingRow
	if err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		filter := cal.Apply(filter)
		fromIdx := filter.nextArg()
		query := fmt.Sprintf(`
		WITH %[2]s,
		daily AS (
			SELECT outing_day AS day, SUM(%[1]s) AS value
			FROM outings
			WHERE outing_day >= $%[3]d::date - %[5]d AND outing_day < $%[4]d::date
			GROUP BY day
		)
		SELECT EXTRACT(YEAR FROM date)::int AS year, date, value
		FROM (
			SELECT series.date,
			       COALESCE(SUM(daily.value) OVER (
			           ORDER BY series.date ROWS BETWEEN %[5]d PRECEDING AND 1 PRECEDING
			       ), 0)::float8 AS value
			FROM (
				SELECT $%[3]d::date + n AS date
				FROM generate_series(-%[5]d, $%[4]d::date - $%[3]d::date) AS n
			) series
			LEFT JOIN daily ON daily.day = series.date
		) windows
		WHERE date >= $%[3]d::date AND (date - $%[3]d::date) %% %[6]d = 0
		ORDER BY date`,
			col, CountedOutingsSQL(metricCountingArea(col), filter), fromIdx, fromIdx+1, periodDays, step,
		)

		rows, err := tx.Query(ctx, query, filter.QueryArgs(accountID, fromDate, toDate)...)
		if err != nil {
			return err
		}
		defer rows.Close()

		result = []YearProgressionRollingRow{}
		for rows.Next() {
			var row YearProgressionRollingRow
			if err := rows.Scan(&row.Year, &row.Date, &row.Value); err != nil {
				return fmt.Errorf("scan year progression rolling: %w", err)
			}
			result = append(result, row)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("get year progression rolling: %w", err)
	}
	return result, nil
}
