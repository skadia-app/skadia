package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// HRVPoint is the HRV on one day, for chart rendering: the weekly mean, and the
// value of the day itself. One of them can be missing.
type HRVPoint struct {
	Date     string   `json:"date"`
	RMSSD    *float64 `json:"rmssd"`
	DayRMSSD *float64 `json:"day_rmssd"`
}

// The health analytics below answer a request in one account-bound snapshot.
// from and to are whole calendar days; a nil to ends on the present day of
// the account, which the reader takes from the profile in the same snapshot.

// GetHRVAnalysis returns the weekly mean that the platform or the device
// reports and the value of the day for each day of a time range, see HRVDays.
func (db *DB) GetHRVAnalysis(ctx context.Context, userID string, from time.Time, to *time.Time) ([]HRVPoint, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]HRVPoint, error) { return hrvAnalysis(ctx, r, from, to) })
}

func hrvAnalysis(ctx context.Context, r *healthRead, from time.Time, end *time.Time) ([]HRVPoint, error) {
	to, err := r.lastDay(ctx, end)
	if err != nil {
		return nil, err
	}
	profile, err := r.accountProfile(ctx)
	if err != nil {
		return nil, err
	}
	days, err := HRVDays(ctx, r.tx, r.userID, from.Format(time.DateOnly), to.Format(time.DateOnly), profile.TimeZone, nil)
	if err != nil {
		return nil, fmt.Errorf("get hrv analysis: %w", err)
	}
	result := []HRVPoint{}
	for _, d := range days {
		if d.WeeklyAvgMS != nil || d.RmssdMS != nil {
			result = append(result, HRVPoint{Date: d.Day.Format(time.DateOnly), RMSSD: d.WeeklyAvgMS, DayRMSSD: d.RmssdMS})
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

// hrvCorrelationQuery adds up the load of each day once and joins the days, not
// the activities, with the HRV. The bounds on the start leave room for every time
// zone.
func hrvCorrelationQuery() string {
	return `
		WITH load AS MATERIALIZED (
			SELECT ` + activityLocalDateSQL("a") + ` AS day, SUM(a.tss) AS tss
			FROM public.activities a
			WHERE a.user_id = $1::uuid
			  AND a.started_at >= ($2::date - 2)::timestamp AT TIME ZONE 'UTC'
			  AND a.started_at < ($3::date + 1)::timestamp AT TIME ZONE 'UTC'
			  AND ` + countedUnitsOfUserSQL(CountingLoad, "$1::uuid") + `
			GROUP BY day
		)
		SELECT h.calendar_date, h.weekly_avg_ms, COALESCE(load.tss, 0)
		FROM public.health_hrv_days($1::uuid, $2::date, $3::date, $4) h
		LEFT JOIN load ON load.day = h.calendar_date - 1
		WHERE h.weekly_avg_ms IS NOT NULL
		ORDER BY h.calendar_date
	`
}

// GetHRVCorrelation loads paired HRV/TSS data for Pearson-correlation analysis.
// TSS is summed from activities on the day *before* the HRV measurement.
// The HRV is the weekly mean of the day, as in GetHRVAnalysis.
func (db *DB) GetHRVCorrelation(ctx context.Context, userID string, from time.Time, to *time.Time) ([]HRVCorrelationPoint, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]HRVCorrelationPoint, error) {
		to, err := r.lastDay(ctx, to)
		if err != nil {
			return nil, err
		}
		profile, err := r.accountProfile(ctx)
		if err != nil {
			return nil, err
		}
		rows, err := r.tx.Query(ctx, hrvCorrelationQuery(), r.userID, from.Format(time.DateOnly), to.Format(time.DateOnly), profile.TimeZone)
		if err != nil {
			return nil, fmt.Errorf("get hrv correlation: %w", err)
		}
		result, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p HRVCorrelationPoint, err error) {
			var date time.Time
			err = row.Scan(&date, &p.RMSSD, &p.DailyTSS)
			p.Date = date.Format(time.DateOnly)
			return p, err
		})
		if err != nil {
			return nil, fmt.Errorf("read hrv correlation: %w", err)
		}
		if result == nil {
			result = []HRVCorrelationPoint{}
		}
		return result, nil
	})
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

	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return replaceRRIntervalsTx(ctx, tx, activityID, intervals)
	})
}

func replaceRRIntervalsTx(ctx context.Context, tx pgx.Tx, activityID string, intervals []uint16) error {
	if _, err := tx.Exec(ctx, `DELETE FROM activity_rr_intervals WHERE activity_id = $1`, activityID); err != nil {
		return fmt.Errorf("delete rr intervals: %w", err)
	}
	return copyRRIntervalsTx(ctx, tx, activityID, intervals)
}

func copyRRIntervalsTx(ctx context.Context, tx pgx.Tx, activityID string, intervals []uint16) error {
	if len(intervals) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"activity_rr_intervals"}, []string{"activity_id", "seq", "rr_ms"},
		pgx.CopyFromSlice(len(intervals), func(i int) ([]any, error) { return []any{activityID, i, int16(intervals[i])}, nil }))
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
func (db *DB) GetSleepAnalytics(ctx context.Context, userID string, from time.Time, to *time.Time) ([]SleepAnalyticsPoint, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]SleepAnalyticsPoint, error) { return sleepAnalytics(ctx, r, from, to) })
}

// healthNights returns the stored nights of whole calendar days.
func healthNights(ctx context.Context, r *healthRead, from time.Time, end *time.Time) ([]model.HealthSleep, error) {
	to, err := r.lastDay(ctx, end)
	if err != nil {
		return nil, err
	}
	return listHealth(ctx, r, sleepRecords, from.Format(time.DateOnly), to.Format(time.DateOnly))
}

func sleepAnalytics(ctx context.Context, r *healthRead, from time.Time, to *time.Time) ([]SleepAnalyticsPoint, error) {
	nights, err := healthNights(ctx, r, from, to)
	if err != nil {
		return nil, fmt.Errorf("get sleep analytics: %w", err)
	}
	result := make([]SleepAnalyticsPoint, len(nights))
	for i, n := range nights {
		result[i] = SleepAnalyticsPoint{Date: n.CalendarDate, DurationMin: wholeMinutes(n.SleepSeconds), ScoreOverall: n.ScoreOverall}
		// Shares need every stage.
		if n.DeepSeconds != nil && n.LightSeconds != nil && n.RemSeconds != nil {
			if total := *n.DeepSeconds + *n.LightSeconds + *n.RemSeconds; total > 0 {
				result[i].DeepSleepPct = new(float64(*n.DeepSeconds) * 100 / float64(total))
				result[i].RemSleepPct = new(float64(*n.RemSeconds) * 100 / float64(total))
			}
		}
	}
	return result, nil
}

// WeightPoint is a single body-weight measurement for analytics.
type WeightPoint struct {
	Date       string   `json:"date"`
	WeightKg   float64  `json:"weight_kg"`
	BodyFatPct *float64 `json:"body_fat_pct"`
}

// GetWeightAnalytics returns the weight entries of whole calendar days in kg.
func (db *DB) GetWeightAnalytics(ctx context.Context, userID string, from time.Time, to *time.Time) ([]WeightPoint, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]WeightPoint, error) { return weightAnalytics(ctx, r, from, to) })
}

func weightAnalytics(ctx context.Context, r *healthRead, from time.Time, end *time.Time) ([]WeightPoint, error) {
	to, err := r.lastDay(ctx, end)
	if err != nil {
		return nil, err
	}
	entries, err := listHealth(ctx, r, weightRecords, from.Format(time.DateOnly), to.Format(time.DateOnly))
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
// Included metrics: RHR, HRV of the day and weekly mean, sleep duration, sleep score, weight, steps, stress, body battery.
// The four source readers run one after another in the same snapshot: a
// transaction serves one query at a time.
func (db *DB) GetHealthMetrics(ctx context.Context, userID string, from time.Time, to *time.Time) ([]HealthMetric, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]HealthMetric, error) { return healthMetrics(ctx, r, from, to) })
}

func healthMetrics(ctx context.Context, r *healthRead, from time.Time, end *time.Time) ([]HealthMetric, error) {
	to, err := r.lastDay(ctx, end)
	if err != nil {
		return nil, err
	}
	hrvDayMetric, hrvMetric, err := healthMetricsFromHRV(ctx, r, from, to)
	if err != nil {
		return nil, err
	}
	sleepDurMetric, sleepScoreMetric, err := healthMetricsFromSleep(ctx, r, from, to)
	if err != nil {
		return nil, err
	}
	weightMetric, err := healthMetricFromWeight(ctx, r, from, to)
	if err != nil {
		return nil, err
	}
	rhrMetric, stepsMetric, stressMetric, bbMetric, err := healthMetricsFromDailySummary(ctx, r, from, to)
	if err != nil {
		return nil, err
	}

	// Assemble result in the original stable order.
	metrics := []HealthMetric{}
	for _, m := range []*HealthMetric{rhrMetric, hrvDayMetric, hrvMetric, sleepDurMetric, sleepScoreMetric, weightMetric, stepsMetric, stressMetric, bbMetric} {
		if m != nil {
			metrics = append(metrics, *m)
		}
	}
	return metrics, nil
}

// healthMetricsFromHRV builds the series of the daily values and of the weekly
// means of the HRV.
func healthMetricsFromHRV(ctx context.Context, r *healthRead, from, to time.Time) (day, weekly *HealthMetric, err error) {
	days, err := hrvAnalysis(ctx, r, from, &to)
	if err != nil {
		return nil, nil, err
	}
	var values, means []HealthMetricPoint
	for _, d := range days {
		if d.DayRMSSD != nil {
			values = append(values, HealthMetricPoint{Date: d.Date, Value: *d.DayRMSSD})
		}
		if d.RMSSD != nil {
			means = append(means, HealthMetricPoint{Date: d.Date, Value: *d.RMSSD})
		}
	}
	return buildMetricFromPoints(values, "hrv_day", "ms"), buildMetricFromPoints(means, "hrv_rmssd", "ms"), nil
}

// healthMetricsFromSleep builds the series of the sleep duration and of the
// sleep score. A night without one of them has no point in that series.
func healthMetricsFromSleep(ctx context.Context, r *healthRead, from, to time.Time) (duration, score *HealthMetric, err error) {
	nights, err := healthNights(ctx, r, from, &to)
	if err != nil {
		return nil, nil, err
	}
	var durations, scores []HealthMetricPoint
	for _, n := range nights {
		if n.SleepSeconds != nil {
			durations = append(durations, HealthMetricPoint{Date: n.CalendarDate, Value: float64(*n.SleepSeconds) / 60})
		}
		if n.ScoreOverall != nil {
			scores = append(scores, HealthMetricPoint{Date: n.CalendarDate, Value: float64(*n.ScoreOverall)})
		}
	}
	return buildMetricFromPoints(durations, "sleep_duration", "min"), buildMetricFromPoints(scores, "sleep_score", "pts"), nil
}

// healthMetricFromWeight builds a HealthMetric from the weight entries.
func healthMetricFromWeight(ctx context.Context, r *healthRead, from, to time.Time) (*HealthMetric, error) {
	entries, err := weightAnalytics(ctx, r, from, &to)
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
func healthMetricsFromDailySummary(ctx context.Context, r *healthRead, from, to time.Time) (rhr, steps, stress, bb *HealthMetric, err error) {
	rows, err := r.tx.Query(ctx, `
		SELECT
			calendar_date::text,
			resting_heart_rate::float,
			total_steps::float,
			stress_avg::float,
			body_battery_max::float
		FROM public.health_daily_summary
		WHERE user_id = $1
		  AND (resting_heart_rate IS NOT NULL OR total_steps IS NOT NULL OR stress_avg IS NOT NULL OR body_battery_max IS NOT NULL)
		  AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date
	`, r.userID, from.Format("2006-01-02"), to.Format("2006-01-02"))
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
	ActivityID   string    `json:"activity_id"`
	CalendarDate string    `json:"calendar_date"`
	StartedAt    time.Time `json:"started_at"`
	AvgGlucose   float64   `json:"avg_glucose"`
}

// GetActivityGlucose returns the average glucose of each activity that counts
// for a day from..to, by start time. The day is the same as for the training
// load.
func (db *DB) GetActivityGlucose(ctx context.Context, userID string, from, to time.Time) ([]ActivityGlucosePoint, error) {
	var points []ActivityGlucosePoint
	err := db.withUnknownZones(ctx, userID, func(broken []string) error {
		// Local days differ from UTC days by less than a day. The end for the
		// streams leaves room for long recordings and spares the newer chunks.
		rows, err := db.Pool.Query(ctx, `
			SELECT a.id::text, to_char(d.day, 'YYYY-MM-DD'), a.started_at, AVG(s.glucose_mg_dl)
			FROM activities a
			JOIN users u ON u.id = a.user_id
			CROSS JOIN LATERAL (SELECT `+activityLoadDaySQL("a.started_at", "$4::text[]")+` AS day) d
			JOIN activity_streams s ON s.activity_id = a.id
			WHERE a.user_id = $1
			  AND `+visibleActivityFilter+`
			  AND d.day BETWEEN $2::date AND $3::date
			  AND a.started_at BETWEEN $2::date - interval '2 days' AND $3::date + interval '2 days'
			  AND s.glucose_mg_dl IS NOT NULL
			  AND `+ShownPointSQL("a", "s.time")+`
			  AND s.time BETWEEN $2::date - interval '2 days' AND $3::date + interval '60 days'
			GROUP BY a.id, d.day, a.started_at
			ORDER BY a.started_at
		`, userID, from, to, broken)
		if err != nil {
			return err
		}
		points, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ActivityGlucosePoint])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get activity glucose: %w", err)
	}
	return points, nil
}
