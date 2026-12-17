package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
)

// HRVPoint is a single HRV data point for chart rendering.
// RMSSD values come from the rolling 7-day HRV average stored in health_readiness_scores
// (imported from Garmin TrainingReadiness). SDRR and TimeOfDay are no longer populated.
type HRVPoint struct {
	Date  string   `json:"date"`
	RMSSD *float64 `json:"rmssd"`
}

// GetHRVAnalysis loads daily HRV data for chart display over a time range.
// Source: health_readiness_scores.hrv_weekly_avg_ms (rolling 7-day average from Garmin).
func (db *DB) GetHRVAnalysis(ctx context.Context, userID string, from, to time.Time) ([]HRVPoint, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			calendar_date::text AS date,
			hrv_weekly_avg_ms::float AS rmssd
		FROM health_readiness_scores
		WHERE user_id = $1
		  AND hrv_weekly_avg_ms IS NOT NULL
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date ASC
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("get hrv analysis: %w", err)
	}
	defer rows.Close()

	var result []HRVPoint
	for rows.Next() {
		var p HRVPoint
		if err := rows.Scan(&p.Date, &p.RMSSD); err != nil {
			return nil, fmt.Errorf("scan hrv point: %w", err)
		}
		result = append(result, p)
	}
	if result == nil {
		result = []HRVPoint{}
	}
	return result, rows.Err()
}

// HRVCorrelationPoint links daily RMSSD to the prior day's TSS.
type HRVCorrelationPoint struct {
	Date     string  `json:"date"`
	RMSSD    float64 `json:"rmssd"`
	DailyTSS float64 `json:"daily_tss"`
}

// GetHRVCorrelation loads paired HRV/TSS data for Pearson-correlation analysis.
// TSS is summed from activities on the day *before* the HRV measurement.
// HRV source: health_readiness_scores.hrv_weekly_avg_ms (rolling 7-day average from Garmin).
func (db *DB) GetHRVCorrelation(ctx context.Context, userID string, from, to time.Time) ([]HRVCorrelationPoint, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			h.calendar_date        AS date,
			h.hrv_weekly_avg_ms::float AS rmssd,
			COALESCE(SUM(a.tss), 0)   AS daily_tss
		FROM health_readiness_scores h
		LEFT JOIN activities a
			ON  a.user_id      = h.user_id
			AND (a.started_at AT TIME ZONE COALESCE(a.timezone, 'UTC'))::date = h.calendar_date - INTERVAL '1 day'
		WHERE h.user_id = $1
		  AND h.hrv_weekly_avg_ms IS NOT NULL
		  AND h.calendar_date BETWEEN $2::date AND $3::date
		GROUP BY h.calendar_date, h.hrv_weekly_avg_ms
		ORDER BY date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("get hrv correlation: %w", err)
	}
	defer rows.Close()

	var result []HRVCorrelationPoint
	for rows.Next() {
		var p HRVCorrelationPoint
		var date time.Time
		if err := rows.Scan(&date, &p.RMSSD, &p.DailyTSS); err != nil {
			return nil, fmt.Errorf("scan hrv correlation point: %w", err)
		}
		p.Date = date.Format(time.DateOnly)
		result = append(result, p)
	}
	if result == nil {
		result = []HRVCorrelationPoint{}
	}
	return result, rows.Err()
}

// GetRRIntervals loads raw R-R interval values for an activity (for DFA-alpha1).
// Returns an empty slice when the activity has no stored R-R data.
func (db *DB) GetRRIntervals(ctx context.Context, activityID string) ([]int16, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT rr_ms
		FROM activity_rr_intervals
		WHERE activity_id = $1
		ORDER BY seq
	`, activityID)
	if err != nil {
		// Table may not exist yet — return empty gracefully.
		return nil, fmt.Errorf("get rr intervals: %w", err)
	}
	defer rows.Close()

	var result []int16
	for rows.Next() {
		var v int16
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan rr interval: %w", err)
		}
		result = append(result, v)
	}
	if result == nil {
		result = []int16{}
	}
	return result, rows.Err()
}

// InsertRRIntervals stores raw R-R intervals (in ms) for an activity.
// Existing rows for the activity are replaced on re-import (DELETE + CopyFrom).
func (db *DB) InsertRRIntervals(ctx context.Context, activityID string, intervals []uint16) error {
	if len(intervals) == 0 {
		return nil
	}

	if _, err := db.Pool.Exec(ctx,
		`DELETE FROM activity_rr_intervals WHERE activity_id = $1`, activityID,
	); err != nil {
		return fmt.Errorf("delete rr intervals: %w", err)
	}

	rows := make([][]any, len(intervals))
	for i, rr := range intervals {
		rows[i] = []any{activityID, i, int16(rr)}
	}

	_, err := db.Pool.CopyFrom(ctx,
		pgx.Identifier{"activity_rr_intervals"},
		[]string{"activity_id", "seq", "rr_ms"},
		pgx.CopyFromRows(rows),
	)
	if err != nil {
		return fmt.Errorf("copy rr intervals: %w", err)
	}
	return nil
}

// SleepAnalyticsPoint is a daily sleep summary for analytics charts.
type SleepAnalyticsPoint struct {
	Date         string   `json:"date"`
	DurationMin  *int     `json:"duration_min"`
	ScoreOverall *int     `json:"score_overall"`
	DeepSleepPct *float64 `json:"deep_sleep_pct"`
	RemSleepPct  *float64 `json:"rem_sleep_pct"`
}

// GetSleepAnalytics returns sleep metrics per day for the given time range.
func (db *DB) GetSleepAnalytics(ctx context.Context, userID string, from, to time.Time) ([]SleepAnalyticsPoint, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			calendar_date::text,
			CASE
				WHEN (COALESCE(deep_seconds,0) + COALESCE(light_seconds,0) + COALESCE(rem_seconds,0)) > 0
				THEN (COALESCE(deep_seconds,0) + COALESCE(light_seconds,0) + COALESCE(rem_seconds,0)) / 60
				ELSE NULL
			END AS duration_min,
			score_overall,
			CASE WHEN COALESCE(deep_seconds,0) + COALESCE(light_seconds,0) + COALESCE(rem_seconds,0) > 0
				THEN deep_seconds * 100.0 / NULLIF(deep_seconds + light_seconds + rem_seconds, 0)
				ELSE NULL
			END AS deep_sleep_pct,
			CASE WHEN COALESCE(deep_seconds,0) + COALESCE(light_seconds,0) + COALESCE(rem_seconds,0) > 0
				THEN rem_seconds * 100.0 / NULLIF(deep_seconds + light_seconds + rem_seconds, 0)
				ELSE NULL
			END AS rem_sleep_pct
		FROM health_sleep
		WHERE user_id = $1
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("get sleep analytics: %w", err)
	}
	defer rows.Close()

	var result []SleepAnalyticsPoint
	for rows.Next() {
		var p SleepAnalyticsPoint
		if err := rows.Scan(&p.Date, &p.DurationMin, &p.ScoreOverall, &p.DeepSleepPct, &p.RemSleepPct); err != nil {
			return nil, fmt.Errorf("scan sleep analytics: %w", err)
		}
		result = append(result, p)
	}
	if result == nil {
		result = []SleepAnalyticsPoint{}
	}
	return result, rows.Err()
}

// WeightPoint is a single body-weight measurement for analytics.
type WeightPoint struct {
	Date       string   `json:"date"`
	WeightKg   float64  `json:"weight_kg"`
	BodyFatPct *float64 `json:"body_fat_pct"`
}

// GetWeightAnalytics returns weight entries for the given time range.
// weight_g is stored in grams; this method converts to kg.
func (db *DB) GetWeightAnalytics(ctx context.Context, userID string, from, to time.Time) ([]WeightPoint, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			measured_at_utc::date::text AS date,
			weight_g / 1000.0           AS weight_kg,
			body_fat_pct
		FROM health_weight_entries
		WHERE user_id = $1
		  AND measured_at_utc BETWEEN $2 AND $3
		ORDER BY measured_at_utc
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get weight analytics: %w", err)
	}
	defer rows.Close()

	var result []WeightPoint
	for rows.Next() {
		var p WeightPoint
		if err := rows.Scan(&p.Date, &p.WeightKg, &p.BodyFatPct); err != nil {
			return nil, fmt.Errorf("scan weight point: %w", err)
		}
		result = append(result, p)
	}
	if result == nil {
		result = []WeightPoint{}
	}
	return result, rows.Err()
}

// HealthMetricPoint is a single value/date pair used inside HealthMetric.
type HealthMetricPoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
}

// HealthMetric aggregates a health data series with trend information.
type HealthMetric struct {
	Name    string              `json:"name"`
	Current float64             `json:"current"`
	Unit    string              `json:"unit"`
	Trend   float64             `json:"trend"` // +/- % vs. previous 7 days
	Points  []HealthMetricPoint `json:"points"`
}

// GetHealthMetrics returns aggregated health metric grid values for the given period.
// Included metrics: RHR, HRV, sleep duration, sleep score, weight, steps, stress, body battery.
// 6 sub-queries run in parallel via errgroup (capped at 3 concurrent via SetLimit);
// steps/stress/body-battery share one query against health_daily_summary.
func (db *DB) GetHealthMetrics(ctx context.Context, userID string, from, to time.Time) ([]HealthMetric, error) {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(3) // cap parallel DB queries to avoid pgxpool starvation under burst load

	var (
		rhrMetric        *HealthMetric
		hrvMetric        *HealthMetric
		sleepDurMetric   *HealthMetric
		sleepScoreMetric *HealthMetric
		weightMetric     *HealthMetric
		stepsMetric      *HealthMetric
		stressMetric     *HealthMetric
		bbMetric         *HealthMetric
	)

	g.Go(func() error {
		var err error
		rhrMetric, err = db.healthMetricFromDailyRHR(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		hrvMetric, err = db.healthMetricFromHRV(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		sleepDurMetric, err = db.healthMetricFromSleepDuration(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		sleepScoreMetric, err = db.healthMetricFromSleepScore(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		weightMetric, err = db.healthMetricFromWeight(gctx, userID, from, to)
		return err
	})
	// Steps, stress, and body battery all read health_daily_summary with the same
	// WHERE clause; collapse into one round-trip.
	g.Go(func() error {
		var err error
		stepsMetric, stressMetric, bbMetric, err = db.healthMetricFromDailySummaryTriple(gctx, userID, from, to)
		return err
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	// Assemble result in the original stable order.
	metrics := []HealthMetric{}
	for _, m := range []*HealthMetric{rhrMetric, hrvMetric, sleepDurMetric, sleepScoreMetric, weightMetric, stepsMetric, stressMetric, bbMetric} {
		if m != nil {
			metrics = append(metrics, *m)
		}
	}
	return metrics, nil
}

// healthMetricFromDailyRHR builds an RHR HealthMetric from health_daily_summary.
func (db *DB) healthMetricFromDailyRHR(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT calendar_date::text, resting_heart_rate::float
		FROM health_daily_summary
		WHERE user_id = $1
		  AND resting_heart_rate IS NOT NULL
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []HealthMetricPoint
	for rows.Next() {
		var p HealthMetricPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, fmt.Errorf("scan metric rhr: %w", err)
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return buildMetricFromPoints(points, "rhr", "bpm"), nil
}

// healthMetricFromHRV builds an HRV-mean HealthMetric from health_readiness_scores.
// Uses hrv_weekly_avg_ms (rolling 7-day average from Garmin TrainingReadiness).
func (db *DB) healthMetricFromHRV(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT calendar_date::text AS date, hrv_weekly_avg_ms::float AS value
		FROM health_readiness_scores
		WHERE user_id = $1
		  AND hrv_weekly_avg_ms IS NOT NULL
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []HealthMetricPoint
	for rows.Next() {
		var p HealthMetricPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, fmt.Errorf("scan metric hrv_rmssd: %w", err)
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return buildMetricFromPoints(points, "hrv_rmssd", "ms"), nil
}

// healthMetricFromSleepDuration builds a sleep-duration HealthMetric from health_sleep.
func (db *DB) healthMetricFromSleepDuration(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			calendar_date::text,
			((COALESCE(deep_seconds,0) + COALESCE(light_seconds,0) + COALESCE(rem_seconds,0)) / 60.0)::float
		FROM health_sleep
		WHERE user_id = $1
		  AND calendar_date BETWEEN $2::date AND $3::date
		  AND (deep_seconds IS NOT NULL OR light_seconds IS NOT NULL OR rem_seconds IS NOT NULL)
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []HealthMetricPoint
	for rows.Next() {
		var p HealthMetricPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, fmt.Errorf("scan metric sleep_duration: %w", err)
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return buildMetricFromPoints(points, "sleep_duration", "min"), nil
}

// healthMetricFromSleepScore builds a sleep-score HealthMetric from health_sleep.
func (db *DB) healthMetricFromSleepScore(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT calendar_date::text, score_overall::float
		FROM health_sleep
		WHERE user_id = $1
		  AND score_overall IS NOT NULL
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []HealthMetricPoint
	for rows.Next() {
		var p HealthMetricPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, fmt.Errorf("scan metric sleep_score: %w", err)
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return buildMetricFromPoints(points, "sleep_score", "pts"), nil
}

// healthMetricFromWeight builds a weight HealthMetric from health_weight_entries.
func (db *DB) healthMetricFromWeight(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT measured_at_utc::date::text, (weight_g / 1000.0)::float
		FROM health_weight_entries
		WHERE user_id = $1
		  AND measured_at_utc BETWEEN $2 AND $3
		ORDER BY measured_at_utc
	`, userID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []HealthMetricPoint
	for rows.Next() {
		var p HealthMetricPoint
		if err := rows.Scan(&p.Date, &p.Value); err != nil {
			return nil, fmt.Errorf("scan metric weight: %w", err)
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return buildMetricFromPoints(points, "weight", "kg"), nil
}

// healthMetricFromDailySummaryTriple fetches steps, stress, and body battery in a single
// query against health_daily_summary (all share the same table and WHERE clause).
// Rows where a column is NULL are excluded from the respective metric's point series.
func (db *DB) healthMetricFromDailySummaryTriple(ctx context.Context, userID string, from, to time.Time) (steps, stress, bb *HealthMetric, err error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			calendar_date::text,
			total_steps::float,
			stress_avg::float,
			body_battery_max::float
		FROM health_daily_summary
		WHERE user_id = $1
		  AND (total_steps IS NOT NULL OR stress_avg IS NOT NULL OR body_battery_max IS NOT NULL)
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	var stepsPoints, stressPoints, bbPoints []HealthMetricPoint
	for rows.Next() {
		var date string
		var totalSteps, stressAvg, bodyBatteryMax *float64
		if err := rows.Scan(&date, &totalSteps, &stressAvg, &bodyBatteryMax); err != nil {
			return nil, nil, nil, fmt.Errorf("scan daily summary triple: %w", err)
		}
		if totalSteps != nil {
			stepsPoints = append(stepsPoints, HealthMetricPoint{Date: date, Value: *totalSteps})
		}
		if stressAvg != nil {
			stressPoints = append(stressPoints, HealthMetricPoint{Date: date, Value: *stressAvg})
		}
		if bodyBatteryMax != nil {
			bbPoints = append(bbPoints, HealthMetricPoint{Date: date, Value: *bodyBatteryMax})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}

	steps = buildMetricFromPoints(stepsPoints, "steps", "steps")
	stress = buildMetricFromPoints(stressPoints, "stress", "pts")
	bb = buildMetricFromPoints(bbPoints, "body_battery", "pts")
	return steps, stress, bb, nil
}

// buildMetricFromPoints assembles a HealthMetric from a pre-scanned point slice.
// Returns nil when there are no points (no data for the period).
func buildMetricFromPoints(points []HealthMetricPoint, name, unit string) *HealthMetric {
	if len(points) == 0 {
		return nil
	}
	current := points[len(points)-1].Value
	var sumRecent, sumPrior float64
	var cntRecent, cntPrior int
	n := len(points)
	for i, p := range points {
		if i >= n-7 {
			sumRecent += p.Value
			cntRecent++
		} else if i >= n-14 {
			sumPrior += p.Value
			cntPrior++
		}
	}
	var trend float64
	if cntPrior > 0 && cntRecent > 0 {
		avgRecent := sumRecent / float64(cntRecent)
		avgPrior := sumPrior / float64(cntPrior)
		if avgPrior != 0 {
			trend = (avgRecent - avgPrior) / avgPrior * 100
		}
	}
	return &HealthMetric{
		Name:    name,
		Current: current,
		Unit:    unit,
		Trend:   trend,
		Points:  points,
	}
}

// ActivityGlucosePoint holds average blood glucose for one activity.
type ActivityGlucosePoint struct {
	ActivityID string  `json:"activity_id"`
	StartedAt  string  `json:"started_at"`
	AvgGlucose float64 `json:"avg_glucose"`
}

// GetActivityGlucose returns per-activity average glucose values for a user
// within the given time range, ordered by activity start time ascending.
func (db *DB) GetActivityGlucose(ctx context.Context, userID string, from, to time.Time) ([]ActivityGlucosePoint, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			a.id AS activity_id,
			a.started_at::text AS started_at,
			AVG(s.glucose_mg_dl) AS avg_glucose
		FROM activities a
		JOIN activity_streams s ON s.activity_id = a.id
		WHERE a.user_id = $1
		  AND s.glucose_mg_dl IS NOT NULL
		  AND a.started_at BETWEEN $2 AND $3
		  AND s.time >= $2 AND s.time < $3
		GROUP BY a.id, a.started_at
		ORDER BY a.started_at ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get activity glucose: %w", err)
	}
	defer rows.Close()

	var result []ActivityGlucosePoint
	for rows.Next() {
		var p ActivityGlucosePoint
		if err := rows.Scan(&p.ActivityID, &p.StartedAt, &p.AvgGlucose); err != nil {
			return nil, fmt.Errorf("scan activity glucose point: %w", err)
		}
		result = append(result, p)
	}
	if result == nil {
		result = []ActivityGlucosePoint{}
	}
	return result, rows.Err()
}
