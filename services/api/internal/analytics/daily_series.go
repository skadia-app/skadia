package analytics

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// dailySeriesSQL holds one query per metric. Each returns a calendar day as
// text and its value for the last $2 days of user $1. $3 is the account zone.
// HRV has no entry: its value of the day comes from database.HRVDays.
var dailySeriesSQL = map[string]string{
	"resting_hr": `
		SELECT calendar_date::text, resting_heart_rate::float
		FROM health_daily_summary
		WHERE user_id = $1 AND calendar_date > (now() AT TIME ZONE $3)::date - $2::int
		  AND resting_heart_rate > 0`,
	"sleep_score": `
		SELECT calendar_date::text, score_overall::float
		FROM health_sleep
		WHERE user_id = $1 AND calendar_date > (now() AT TIME ZONE $3)::date - $2::int
		  AND score_overall IS NOT NULL`,
	"spo2": `
		SELECT day::text, avg(spo2_pct)
		FROM health_spo2_snapshots
		CROSS JOIN LATERAL health_local_day(measured_at_utc, metric_meta, source_type, $3) AS day
		WHERE user_id = $1 AND measured_at_utc > now() - ($2::int + 2) * interval '1 day'
		  AND day > (now() AT TIME ZONE $3)::date - $2::int
		  AND spo2_pct > 0
		GROUP BY day`,
	"tss": combinedLoadSQL("tss"),
	"atl": combinedLoadSQL("atl"),
	"ctl": combinedLoadSQL("ctl"),
}

// combinedLoadSQL reads the load over all sports. The table also holds a row per
// sport for the same day.
func combinedLoadSQL(column string) string {
	return `
		SELECT date::text, ` + column + `
		FROM pmc_daily
		WHERE user_id = $1 AND date > (now() AT TIME ZONE $3)::date - $2::int
		  AND sport_group = '__combined__' AND ` + column + ` IS NOT NULL`
}

// fetchDailySeries returns the values of a metric by calendar day for the last
// days, up to today in the account zone.
func fetchDailySeries(ctx context.Context, db *database.DB, userID, metric string, days int) (map[string]float64, error) {
	if metric == "hrv_rmssd" {
		return db.RecentHRVByDay(ctx, userID, days)
	}
	query, ok := dailySeriesSQL[metric]
	if !ok {
		return nil, fmt.Errorf("unknown daily series %q", metric)
	}
	zone, err := db.AccountTimeZone(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := db.Pool.Query(ctx, query, userID, days, zone)
	if err != nil {
		return nil, fmt.Errorf("daily series %s: %w", metric, err)
	}
	series := make(map[string]float64)
	var day string
	var value float64
	if _, err := pgx.ForEachRow(rows, []any{&day, &value}, func() error {
		series[day] = value
		return nil
	}); err != nil {
		return nil, fmt.Errorf("daily series %s: %w", metric, err)
	}
	return series, nil
}

// fetchDailySeriesSet returns the series of all metrics that could be read, and
// the errors of the others.
func fetchDailySeriesSet(ctx context.Context, db *database.DB, userID string, metrics []string, days int) (map[string]map[string]float64, error) {
	set := make(map[string]map[string]float64)
	var failed error
	for _, metric := range metrics {
		series, err := fetchDailySeries(ctx, db, userID, metric, days)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		set[metric] = series
	}
	return set, failed
}
