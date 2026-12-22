package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
)

// HRVPoint is the weekly mean of the HRV on one day, for chart rendering.
type HRVPoint struct {
	Date  string   `json:"date"`
	RMSSD *float64 `json:"rmssd"`
}

// GetHRVAnalysis returns the weekly mean that the platform or the device
// reports for each day of a time range, see HRVDays.
func (db *DB) GetHRVAnalysis(ctx context.Context, userID string, from, to time.Time) ([]HRVPoint, error) {
	zone, err := db.AccountTimeZone(ctx, userID)
	if err != nil {
		return nil, err
	}
	days, err := HRVDays(ctx, db.Pool, userID, from.Format(time.DateOnly), to.Format(time.DateOnly), zone, nil)
	if err != nil {
		return nil, fmt.Errorf("get hrv analysis: %w", err)
	}
	result := []HRVPoint{}
	for _, d := range days {
		if d.WeeklyAvgMS != nil {
			result = append(result, HRVPoint{Date: d.Day.Format(time.DateOnly), RMSSD: d.WeeklyAvgMS})
		}
	}
	return result, nil
}

// HRVCorrelationPoint links daily RMSSD to the prior day's TSS.
type HRVCorrelationPoint struct {
	Date     string  `json:"date"`
	RMSSD    float64 `json:"rmssd"`
	DailyTSS float64 `json:"daily_tss"`
}

func hrvCorrelationQuery() string {
	return `
		SELECT
			h.calendar_date         AS date,
			h.weekly_avg_ms         AS rmssd,
			COALESCE(SUM(a.tss), 0) AS daily_tss
		FROM health_hrv_days($1::uuid, $2::date, $3::date, $4) h
		LEFT JOIN activities a
			ON  a.user_id = $1::uuid
			AND ` + activityLocalDateSQL("a") + ` = h.calendar_date - INTERVAL '1 day'
			AND ` + visibleActivityFilter + `
		WHERE h.weekly_avg_ms IS NOT NULL
		GROUP BY h.calendar_date, h.weekly_avg_ms
		ORDER BY date
	`
}

// GetHRVCorrelation loads paired HRV/TSS data for Pearson-correlation analysis.
// TSS is summed from activities on the day *before* the HRV measurement.
// The HRV is the weekly mean of the day, as in GetHRVAnalysis.
func (db *DB) GetHRVCorrelation(ctx context.Context, userID string, from, to time.Time) ([]HRVCorrelationPoint, error) {
	zone, err := db.AccountTimeZone(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := db.Pool.Query(ctx, hrvCorrelationQuery(), userID, from.Format("2006-01-02"), to.Format("2006-01-02"), zone)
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

// GetWeightAnalytics returns the weight entries of whole calendar days in kg.
func (db *DB) GetWeightAnalytics(ctx context.Context, userID string, from, to time.Time) ([]WeightPoint, error) {
	entries, err := db.GetHealthWeight(ctx, userID, from.Format(time.DateOnly), to.Format(time.DateOnly))
	if err != nil {
		return nil, fmt.Errorf("get weight analytics: %w", err)
	}
	result := make([]WeightPoint, len(entries))
	for i, e := range entries {
		result[i] = WeightPoint{Date: e.CalendarDate, WeightKg: float64(e.WeightG) / 1000, BodyFatPct: e.BodyFatPct}
	}
	return result, nil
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
// Four source-table queries run via errgroup, capped at three concurrent queries.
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
		hrvMetric, err = db.healthMetricFromHRV(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		sleepDurMetric, sleepScoreMetric, err = db.healthMetricsFromSleep(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		weightMetric, err = db.healthMetricFromWeight(gctx, userID, from, to)
		return err
	})
	g.Go(func() error {
		var err error
		rhrMetric, stepsMetric, stressMetric, bbMetric, err = db.healthMetricsFromDailySummary(gctx, userID, from, to)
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

// healthMetricFromHRV builds a HealthMetric from the weekly means of the HRV.
func (db *DB) healthMetricFromHRV(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	days, err := db.GetHRVAnalysis(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	points := make([]HealthMetricPoint, len(days))
	for i, d := range days {
		points[i] = HealthMetricPoint{Date: d.Date, Value: *d.RMSSD}
	}
	return buildMetricFromPoints(points, "hrv_rmssd", "ms"), nil
}

// healthMetricsFromSleep reads duration and score together, retaining each metric's
// own sparse series. A score-only row must not become a zero-duration point.
func (db *DB) healthMetricsFromSleep(ctx context.Context, userID string, from, to time.Time) (duration, score *HealthMetric, err error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			calendar_date::text,
			CASE WHEN deep_seconds IS NOT NULL OR light_seconds IS NOT NULL OR rem_seconds IS NOT NULL
				THEN ((COALESCE(deep_seconds,0) + COALESCE(light_seconds,0) + COALESCE(rem_seconds,0)) / 60.0)::float
			END,
			score_overall::float
		FROM health_sleep
		WHERE user_id = $1
		  AND calendar_date BETWEEN $2::date AND $3::date
		  AND (deep_seconds IS NOT NULL OR light_seconds IS NOT NULL OR rem_seconds IS NOT NULL OR score_overall IS NOT NULL)
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var durationPoints, scorePoints []HealthMetricPoint
	for rows.Next() {
		var date string
		var durationMin, scoreOverall *float64
		if err := rows.Scan(&date, &durationMin, &scoreOverall); err != nil {
			return nil, nil, fmt.Errorf("scan sleep metrics: %w", err)
		}
		if durationMin != nil {
			durationPoints = append(durationPoints, HealthMetricPoint{Date: date, Value: *durationMin})
		}
		if scoreOverall != nil {
			scorePoints = append(scorePoints, HealthMetricPoint{Date: date, Value: *scoreOverall})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return buildMetricFromPoints(durationPoints, "sleep_duration", "min"),
		buildMetricFromPoints(scorePoints, "sleep_score", "pts"), nil
}

// healthMetricFromWeight builds a HealthMetric from the weight entries.
func (db *DB) healthMetricFromWeight(ctx context.Context, userID string, from, to time.Time) (*HealthMetric, error) {
	entries, err := db.GetWeightAnalytics(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	points := make([]HealthMetricPoint, len(entries))
	for i, e := range entries {
		points[i] = HealthMetricPoint{Date: e.Date, Value: e.WeightKg}
	}
	return buildMetricFromPoints(points, "weight", "kg"), nil
}

// healthMetricsFromDailySummary reads RHR, steps, stress, and body battery together.
// Rows where a column is NULL are excluded from the respective metric's point series.
func (db *DB) healthMetricsFromDailySummary(ctx context.Context, userID string, from, to time.Time) (rhr, steps, stress, bb *HealthMetric, err error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			calendar_date::text,
			resting_heart_rate::float,
			total_steps::float,
			stress_avg::float,
			body_battery_max::float
		FROM health_daily_summary
		WHERE user_id = $1
		  AND (resting_heart_rate IS NOT NULL OR total_steps IS NOT NULL OR stress_avg IS NOT NULL OR body_battery_max IS NOT NULL)
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer rows.Close()

	var rhrPoints, stepsPoints, stressPoints, bbPoints []HealthMetricPoint
	for rows.Next() {
		var date string
		var restingHeartRate, totalSteps, stressAvg, bodyBatteryMax *float64
		if err := rows.Scan(&date, &restingHeartRate, &totalSteps, &stressAvg, &bodyBatteryMax); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("scan daily summary metrics: %w", err)
		}
		if restingHeartRate != nil {
			rhrPoints = append(rhrPoints, HealthMetricPoint{Date: date, Value: *restingHeartRate})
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
		return nil, nil, nil, nil, err
	}

	rhr = buildMetricFromPoints(rhrPoints, "rhr", "bpm")
	steps = buildMetricFromPoints(stepsPoints, "steps", "steps")
	stress = buildMetricFromPoints(stressPoints, "stress", "pts")
	bb = buildMetricFromPoints(bbPoints, "body_battery", "pts")
	return rhr, steps, stress, bb, nil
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
		  AND `+visibleActivityFilter+`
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
