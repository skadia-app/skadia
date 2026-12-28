package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// healthRows describes how the rows of one health table are read. Every
// caller gets the same columns, whether it asks for a range or the last row.
type healthRows[T any] struct {
	table   string
	key     string // calendar_date or measured_at_utc
	columns string
	fields  func(*T) []any // scan targets in the order of columns
	window  healthWindow
	height  bool // columns use profile.height_cm, the height of the account
}

// healthWindow selects the rows between two bounds, $2 and $3 of user $1.
type healthWindow struct {
	with, filter string
	localDay     string // join that provides local_day, needs the account zone as $4
}

// Treat date-only bounds as whole account days. Explicit instants retain
// their inclusive boundary. A microsecond is the database timestamp precision.
const healthBounds = `
 WITH account AS (
   SELECT $4::text AS tz
 ), bounds AS (
   SELECT tz,
    CASE WHEN length($2::text)=10 THEN $2::text::date::timestamp AT TIME ZONE tz
         ELSE $2::text::timestamptz END AS first_at,
    CASE WHEN length($3::text)=10 THEN (($3::text::date+1)::timestamp AT TIME ZONE tz) - interval '1 microsecond'
         ELSE $3::text::timestamptz END AS last_at
   FROM account
 )
`

// Date-only bounds describe measurement days. Keep an indexable UTC
// prefilter even when the recorded and account offsets are opposite.
const measurementBounds = healthBounds + `
 , window_bounds AS (
   SELECT *,
     CASE WHEN length($2::text)=10 THEN ($2::text::date::timestamp AT TIME ZONE 'UTC') - interval '14 hours' ELSE first_at END AS scan_start,
     CASE WHEN length($3::text)=10 THEN (($3::text::date+1)::timestamp AT TIME ZONE 'UTC') + interval '14 hours' - interval '1 microsecond' ELSE last_at END AS scan_end
   FROM bounds
 )`

const measurementFilter = `
 WHERE user_id = $1 AND measured_at_utc BETWEEN scan_start AND scan_end
 AND CASE WHEN length($2::text)=10 THEN local_day >= $2::text::date ELSE true END
 AND CASE WHEN length($3::text)=10 THEN local_day <= $3::text::date ELSE true END`

// localDayJoin provides local_day, the calendar day of a reading. It takes the
// account zone from the column tz.
const localDayJoin = ` CROSS JOIN LATERAL (SELECT health_local_day(measured_at_utc, metric_meta, source_type, tz) AS local_day) d `

const localDay = `to_char(local_day, 'YYYY-MM-DD')`

const healthDay = `to_char(calendar_date, 'YYYY-MM-DD')`

var (
	// dayWindow is for tables with one row per calendar day.
	dayWindow = healthWindow{filter: `WHERE user_id = $1 AND calendar_date BETWEEN $2::date AND $3::date`}
	// measurementWindow is for readings that count for the day of their
	// measurement, see the SQL function health_local_day.
	measurementWindow = healthWindow{with: measurementBounds, localDay: localDayJoin,
		filter: `CROSS JOIN window_bounds` + localDayJoin + measurementFilter}
)

// profileOf returns the account values that the rows need. Tables with one
// row per calendar day need none, so their readers do not depend on it.
func (h healthRows[T]) profileOf(ctx context.Context, r *healthRead) (requestAccountProfile, error) {
	if h.window.localDay == "" && !h.height {
		return requestAccountProfile{}, nil
	}
	return r.accountProfile(ctx)
}

// heightJoin provides profile.height_cm from the argument at position.
func heightJoin(position int) string {
	return fmt.Sprintf(" CROSS JOIN (SELECT $%d::int AS height_cm) profile", position)
}

// between returns the rows from..to in ascending order. profile holds the
// zone and the height of the account; the caller has read them in the
// transaction of q.
func (h healthRows[T]) between(ctx context.Context, q healthReader, prefix string, profile requestAccountProfile, userID, from, to string) ([]T, error) {
	source, args := prefix+h.table, []any{userID, from, to}
	if h.window.localDay != "" {
		args = append(args, profile.TimeZone)
	}
	if h.height {
		args = append(args, profile.HeightCm)
		source += heightJoin(len(args))
	}
	rows, err := q.Query(ctx, h.window.with+" SELECT "+h.columns+" FROM "+source+" "+h.window.filter+" ORDER BY "+h.key, args...)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", h.table, err)
	}
	result, err := pgx.CollectRows(rows, h.scan)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", h.table, err)
	}
	return result, nil
}

// latest returns the last row, nil if there is none.
func (h healthRows[T]) latest(ctx context.Context, q pgx.Tx, profile requestAccountProfile, userID string) (*T, error) {
	source, args := requestPrefix(q)+h.table, []any{userID}
	if h.window.localDay != "" {
		source += " CROSS JOIN (SELECT $2::text AS tz) account" + h.window.localDay
		args = append(args, profile.TimeZone)
	}
	if h.height {
		args = append(args, profile.HeightCm)
		source += heightJoin(len(args))
	}
	rows, err := q.Query(ctx, "SELECT "+h.columns+" FROM "+source+" WHERE user_id = $1 ORDER BY "+h.key+" DESC LIMIT 1", args...)
	if err != nil {
		return nil, fmt.Errorf("get latest %s: %w", h.table, err)
	}
	last, err := pgx.CollectExactlyOneRow(rows, h.scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest %s: %w", h.table, err)
	}
	return &last, nil
}

func (h healthRows[T]) scan(row pgx.CollectableRow) (T, error) {
	var record T
	err := row.Scan(h.fields(&record)...)
	return record, err
}

var dailySummaryRecords = healthRows[model.HealthDailySummary]{
	table: "health_daily_summary", key: "calendar_date", window: dayWindow,
	columns: `user_id, ` + healthDay + `, total_steps, step_goal, total_distance_m,
		active_seconds, highly_active_seconds, resting_heart_rate,
		CASE WHEN resting_heart_rate IS NOT NULL THEN health_value_origin(metric_meta, 'resting_heart_rate') END,
		resting_heart_rate_7d_avg, min_heart_rate, max_heart_rate,
		total_calories, active_calories, bmr_calories, stress_avg, body_battery_min, body_battery_max,
		hydration_ml, hydration_goal_ml, source_type, extra_data, created_at`,
	fields: func(s *model.HealthDailySummary) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.TotalSteps, &s.StepGoal, &s.TotalDistanceM,
			&s.ActiveSeconds, &s.HighlyActiveSeconds, &s.RestingHeartRate, &s.RestingHeartRateOrigin,
			&s.RestingHeartRate7dAvg, &s.MinHeartRate, &s.MaxHeartRate,
			&s.TotalCalories, &s.ActiveCalories, &s.BmrCalories, &s.StressAvg, &s.BodyBatteryMin, &s.BodyBatteryMax,
			&s.HydrationML, &s.HydrationGoalML, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		}
	},
}

// GetHealthDailySummaries and the readers below answer a request in one
// account-bound snapshot. An empty bound defaults as in healthRead.dateRange.
func (db *DB) GetHealthDailySummaries(ctx context.Context, userID, from, to string) ([]model.HealthDailySummary, error) {
	return getHealthList(ctx, db, userID, dailySummaryRecords, from, to)
}

// StoredHealthDailySummary returns the summary of one calendar day, nil if
// there is none, for the threshold resolution of the training load
// (pmc.EffectiveThresholds). That resolution runs for imports and
// recomputations, and also when GET /stats/pmc lists the estimated
// thresholds. It reads with the rights of the pool, filtered by user_id, and
// is not account-bound; the health routes use GetHealthDailySummaries.
func (db *DB) StoredHealthDailySummary(ctx context.Context, userID, day string) (*model.HealthDailySummary, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	rows, err := dailySummaryRecords.between(ctx, conn, requestPrefix(conn), requestAccountProfile{}, userID, day, day)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// SleepSecondsSQL is the time asleep of a row of health_sleep, NULL if unknown.
const SleepSecondsSQL = `health_sleep_seconds(deep_seconds, light_seconds, rem_seconds, sleep_start_utc, sleep_end_utc)`

var sleepRecords = healthRows[model.HealthSleep]{
	table: "health_sleep", key: "calendar_date", window: dayWindow,
	columns: `user_id, ` + healthDay + `, sleep_start_utc, sleep_end_utc,
		deep_seconds, light_seconds, rem_seconds, awake_seconds, ` + SleepSecondsSQL + `,
		score_overall, score_quality, score_duration, score_deep, score_rem,
		respiration_avg, awake_count, restless_moments, avg_sleep_stress,
		source_type, extra_data,
		score_light, score_awake_time, score_awakenings, score_combined_awake,
		score_restlessness, score_interruptions, score_recovery,
		created_at`,
	fields: func(s *model.HealthSleep) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.SleepStartUTC, &s.SleepEndUTC,
			&s.DeepSeconds, &s.LightSeconds, &s.RemSeconds, &s.AwakeSeconds, &s.SleepSeconds,
			&s.ScoreOverall, &s.ScoreQuality, &s.ScoreDuration, &s.ScoreDeep, &s.ScoreRem,
			&s.RespirationAvg, &s.AwakeCount, &s.RestlessMoments, &s.AvgSleepStress,
			&s.SourceType, &s.ExtraData,
			&s.ScoreLight, &s.ScoreAwakeTime, &s.ScoreAwakenings, &s.ScoreCombinedAwake,
			&s.ScoreRestlessness, &s.ScoreInterruptions, &s.ScoreRecovery,
			&s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthSleep(ctx context.Context, userID, from, to string) ([]model.HealthSleep, error) {
	return getHealthList(ctx, db, userID, sleepRecords, from, to)
}

// weightBMI is the stored BMI if it was recorded with the stored weight. For
// another weight, for example after a person has corrected an imported one, it
// follows from the height in the profile, else in proportion to the weights.
// The reader passes the height (healthRows.height).
const weightBMI = `COALESCE(
		CASE WHEN COALESCE((metric_meta->'bmi'->>'weight_g')::int, weight_g) = weight_g THEN bmi END,
		CASE WHEN profile.height_cm > 0 THEN round(weight_g * 10.0 / (profile.height_cm * profile.height_cm), 1)::float8 END,
		round((bmi * weight_g / (metric_meta->'bmi'->>'weight_g')::int)::numeric, 1)::float8)`

var weightRecords = healthRows[model.HealthWeightEntry]{
	table: "health_weight_entries", key: "measured_at_utc", window: measurementWindow, height: true,
	columns: `user_id, ` + localDay + `, measured_at_utc, weight_g, ` + weightBMI + `, body_fat_pct, muscle_mass_g, bone_mass_g,
		source_type, extra_data,
		percent_hydration, visceral_fat_mass_g, basal_met, active_met,
		physique_rating, metabolic_age, visceral_fat_rating,
		subcutaneous_fat_pct, protein_pct, skeletal_muscle_pct, lean_body_mass_g, total_body_water_l,
		created_at`,
	fields: func(s *model.HealthWeightEntry) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.MeasuredAtUTC, &s.WeightG, &s.BMI, &s.BodyFatPct, &s.MuscleMassG, &s.BoneMassG,
			&s.SourceType, &s.ExtraData,
			&s.PercentHydration, &s.VisceralFatMassG, &s.BasalMet, &s.ActiveMet,
			&s.PhysiqueRating, &s.MetabolicAge, &s.VisceralFatRating,
			&s.SubcutaneousFatPct, &s.ProteinPct, &s.SkeletalMusclePct, &s.LeanBodyMassG, &s.TotalBodyWaterL,
			&s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthWeight(ctx context.Context, userID, from, to string) ([]model.HealthWeightEntry, error) {
	return getHealthList(ctx, db, userID, weightRecords, from, to)
}

var readinessRecords = healthRows[model.HealthReadinessScore]{
	table: "health_readiness_scores", key: "calendar_date", window: dayWindow,
	columns: `user_id, ` + healthDay + `, score, level, sleep_score, hrv_weekly_avg_ms, recovery_time_min,
		acwr_pct, hrv_factor_pct, sleep_history_factor_pct, stress_history_factor_pct,
		recovery_time_factor_pct, source_type, extra_data, created_at`,
	fields: func(s *model.HealthReadinessScore) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.Score, &s.Level, &s.SleepScore, &s.HRVWeeklyAvgMS, &s.RecoveryTimeMin,
			&s.AcwrPct, &s.HRVFactorPct, &s.SleepHistoryFactorPct, &s.StressHistoryFactorPct,
			&s.RecoveryTimeFactorPct, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthReadiness(ctx context.Context, userID, from, to string) ([]model.HealthReadinessScore, error) {
	return getHealthList(ctx, db, userID, readinessRecords, from, to)
}

var trainingLoadRecords = healthRows[model.HealthTrainingLoad]{
	table: "health_training_load", key: "calendar_date", window: dayWindow,
	columns: `user_id, ` + healthDay + `, atl_acute, ctl_chronic, acwr_pct, acwr_status,
		source_type, extra_data, created_at`,
	fields: func(s *model.HealthTrainingLoad) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.ATLAcute, &s.CTLChronic, &s.AcwrPct, &s.AcwrStatus,
			&s.SourceType, &s.ExtraData, &s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthTrainingLoad(ctx context.Context, userID, from, to string) ([]model.HealthTrainingLoad, error) {
	return getHealthList(ctx, db, userID, trainingLoadRecords, from, to)
}

var stressRecords = healthRows[model.HealthStressSnapshot]{
	table: "health_stress_snapshots", key: "measured_at_utc", window: measurementWindow,
	columns: `user_id, ` + localDay + `, measured_at_utc, stress_level, source_type, extra_data, created_at`,
	fields: func(s *model.HealthStressSnapshot) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.MeasuredAtUTC, &s.StressLevel, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthStress(ctx context.Context, userID, from, to string) ([]model.HealthStressSnapshot, error) {
	return getHealthList(ctx, db, userID, stressRecords, from, to)
}

var spO2Records = healthRows[model.HealthSpO2Snapshot]{
	table: "health_spo2_snapshots", key: "measured_at_utc", window: measurementWindow,
	columns: `user_id, ` + localDay + `, measured_at_utc, spo2_pct, source_type, extra_data, confidence, created_at`,
	fields: func(s *model.HealthSpO2Snapshot) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.MeasuredAtUTC, &s.SpO2Pct, &s.SourceType, &s.ExtraData, &s.Confidence, &s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthSpO2(ctx context.Context, userID, from, to string) ([]model.HealthSpO2Snapshot, error) {
	return getHealthList(ctx, db, userID, spO2Records, from, to)
}

var bloodPressureRecords = healthRows[model.HealthBloodPressure]{
	table: "health_blood_pressure", key: "measured_at_utc", window: measurementWindow,
	columns: `user_id, ` + localDay + `, measured_at_utc, systolic, diastolic, pulse, source_type, extra_data, created_at`,
	fields: func(s *model.HealthBloodPressure) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.MeasuredAtUTC, &s.Systolic, &s.Diastolic, &s.Pulse,
			&s.SourceType, &s.ExtraData, &s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthBloodPressure(ctx context.Context, userID, from, to string) ([]model.HealthBloodPressure, error) {
	return getHealthList(ctx, db, userID, bloodPressureRecords, from, to)
}

var fitnessAgeRecords = healthRows[model.HealthFitnessAge]{
	table: "health_fitness_age", key: "calendar_date", window: dayWindow,
	columns: `user_id, ` + healthDay + `, fitness_age, source_type, extra_data, created_at`,
	fields: func(s *model.HealthFitnessAge) []any {
		return []any{
			&s.UserID, &s.CalendarDate, &s.FitnessAge, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		}
	},
}

func (db *DB) GetHealthFitnessAge(ctx context.Context, userID, from, to string) ([]model.HealthFitnessAge, error) {
	return getHealthList(ctx, db, userID, fitnessAgeRecords, from, to)
}
