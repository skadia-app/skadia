package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// HealthAnalyticsInvalidation returns the work to run once after commit.
// The shared upserts are also used by imports with their own publication.
func (db *DB) HealthAnalyticsInvalidation(userID, kind string, hasPulse bool) func(context.Context) {
	publish := db.PublishHealthAnalytics
	affectsReadiness := hasPulse || kind == "hrv" || kind == "sleep" || kind == "resting_hr"
	if publish == nil || !affectsReadiness {
		return nil
	}
	return func(context.Context) {
		if err := publish(userID); err != nil {
			slog.Warn("health value: analytics invalidate failed", "type", kind, "user_id", userID, "error", err)
		}
	}
}

// --- health_daily_summary ---

var dailySummaryStatement = newHealthStatement("health_daily_summary", `user_id, calendar_date, total_steps, step_goal, total_distance_m,
			active_seconds, highly_active_seconds, resting_heart_rate, resting_heart_rate_7d_avg,
			min_heart_rate, max_heart_rate,
			total_calories, active_calories, bmr_calories, stress_avg, body_battery_min, body_battery_max,
			hydration_ml, hydration_goal_ml, source_type, extra_data`)

// UpsertHealthDailySummary also queues the training load of the activities that
// used another resting pulse for their day, see writeWithLoad.
func (db *DB) UpsertHealthDailySummary(ctx context.Context, s *model.HealthDailySummary) error {
	if s.RestingHeartRate == nil && s.RestingHeartRate7dAvg == nil {
		_, err := writeDailySummary(ctx, db.Pool, s)
		return err
	}
	return db.writeWithLoad(ctx, s.UserID, s.CalendarDate, func(q healthWriter) (bool, error) {
		return writeDailySummary(ctx, q, s)
	})
}

// writeDailySummary reports whether the resting pulse of the day is another one
// than before. That pulse is the one the training load is computed with, see
// pmc.EffectiveThresholds: the daily value, without one the mean of seven days.
func writeDailySummary(ctx context.Context, q healthWriter, s *model.HealthDailySummary) (pulse bool, err error) {
	raw, err := mergeHealth(ctx, q, dailySummaryStatement.upsert, &s.Origin, s.UserID, s.CalendarDate, s.TotalSteps, s.StepGoal, s.TotalDistanceM,
		s.ActiveSeconds, s.HighlyActiveSeconds, s.RestingHeartRate, s.RestingHeartRate7dAvg,
		s.MinHeartRate, s.MaxHeartRate,
		s.TotalCalories, s.ActiveCalories, s.BmrCalories, s.StressAvg, s.BodyBatteryMin, s.BodyBatteryMax,
		s.HydrationML, s.HydrationGoalML, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin))
	if err != nil {
		return false, err
	}
	var stored model.HealthDailySummary
	if err := json.Unmarshal(raw, &stored); err != nil {
		return false, err
	}
	if model.IsManualSource(s.SourceType) {
		if err := json.Unmarshal(raw, s); err != nil {
			return false, err
		}
	}
	return slices.Contains(s.Origin.Changed, "resting_heart_rate") ||
		(stored.RestingHeartRate == nil || *stored.RestingHeartRate <= 0) && slices.Contains(s.Origin.Changed, "resting_heart_rate_7d_avg"), nil
}

// --- health_sleep ---

var sleepStatement = newHealthStatement("health_sleep", `user_id, calendar_date, sleep_start_utc, sleep_end_utc,
			deep_seconds, light_seconds, rem_seconds, awake_seconds,
			score_overall, score_quality, score_duration, score_deep, score_rem,
			respiration_avg, awake_count, restless_moments, avg_sleep_stress,
			source_type, extra_data,
			score_light, score_awake_time, score_awakenings, score_combined_awake,
			score_restlessness, score_interruptions, score_recovery`)

func (db *DB) UpsertHealthSleep(ctx context.Context, s *model.HealthSleep) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return db.UpsertHealthSleepTx(ctx, tx, s) })
}

func (db *DB) UpsertHealthSleepTx(ctx context.Context, tx pgx.Tx, s *model.HealthSleep) error {
	if proceed, err := prepareSleep(ctx, tx, s); !proceed {
		return err
	}
	return writeHealth(ctx, tx, sleepStatement.upsertFor(&s.Origin), s.SourceType, &s.Origin, s, sleepArgs(s)...)
}

func sleepArgs(s *model.HealthSleep) []any {
	return []any{s.UserID, s.CalendarDate, s.SleepStartUTC, s.SleepEndUTC,
		s.DeepSeconds, s.LightSeconds, s.RemSeconds, s.AwakeSeconds,
		s.ScoreOverall, s.ScoreQuality, s.ScoreDuration, s.ScoreDeep, s.ScoreRem,
		s.RespirationAvg, s.AwakeCount, s.RestlessMoments, s.AvgSleepStress,
		s.SourceType, s.ExtraData,
		s.ScoreLight, s.ScoreAwakeTime, s.ScoreAwakenings, s.ScoreCombinedAwake,
		s.ScoreRestlessness, s.ScoreInterruptions, s.ScoreRecovery, healthMetadata(s.SourceType, &s.Origin)}
}

var ErrInvalidSleepStages = errors.New("sleep stages do not fit the total duration")

// LightSleepSeconds computes the remainder without adding untrusted stages.
func LightSleepSeconds(total, deep, rem int) (int, error) {
	if total <= 0 || total > math.MaxInt32 || deep < 0 || rem < 0 || deep > total || rem > total-deep {
		return 0, ErrInvalidSleepStages
	}
	return total - deep - rem, nil
}

// CheckHealthSleepDuration checks the values before they are confirmed. A patch
// of a stored night is checked against the row its remaining stage comes from,
// even if an import runs in between.
func CheckHealthSleepDuration(ctx context.Context, tx pgx.Tx, s *model.HealthSleep, total int) error {
	stored, err := completeSleepDuration(ctx, tx, s, total, false)
	if err != nil {
		return err
	}
	if s.SleepStartUTC != nil && s.SleepEndUTC != nil {
		return checkHealthMerge(ctx, tx, sleepStatement.check, sleepArgs(s)...)
	}
	patch, err := healthPatch(s)
	if err != nil {
		return err
	}
	return checkHealthMerge(ctx, tx, sleepStatement.checkPartial, stored, patch)
}

// UpsertHealthSleepDurationTx writes a night of which the total is known but
// not the light sleep. Only a record with start and end can add a night.
func (db *DB) UpsertHealthSleepDurationTx(ctx context.Context, tx pgx.Tx, s *model.HealthSleep, total int) error {
	if s.SleepStartUTC != nil && s.SleepEndUTC != nil {
		// The lock of the writers that add a night comes before its row.
		if err := lockSleep(ctx, tx, s.UserID); err != nil {
			return err
		}
	}
	if _, err := completeSleepDuration(ctx, tx, s, total, true); err != nil {
		return err
	}
	return db.UpsertHealthSleepTx(ctx, tx, s)
}

// checkOnlySleep keeps one sleep per day. Times that do not touch the stored
// ones of the day belong to another sleep, for example a nap, and would mix with
// its stages. Times that touch a sleep of a neighbouring day are the same sleep.
func checkOnlySleep(ctx context.Context, tx pgx.Tx, s *model.HealthSleep) error {
	var other bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM health_sleep
		WHERE user_id=$1 AND calendar_date BETWEEN $2::date-1 AND $2::date+1 AND sleep_end_utc > sleep_start_utc
		  AND (calendar_date=$2::date) <> (sleep_start_utc < $4 AND sleep_end_utc > $3))`,
		s.UserID, s.CalendarDate, s.SleepStartUTC, s.SleepEndUTC).Scan(&other); err != nil {
		return err
	}
	if other {
		return ErrOtherSleep
	}
	return nil
}

func completeSleepDuration(ctx context.Context, tx pgx.Tx, s *model.HealthSleep, total int, lock bool) ([]byte, error) {
	withTimes := s.SleepStartUTC != nil && s.SleepEndUTC != nil
	if withTimes {
		if err := checkOnlySleep(ctx, tx, s); err != nil {
			return nil, err
		}
	}
	query := `SELECT COALESCE($3::int,deep_seconds,0), COALESCE($4::int,rem_seconds,0), `
	const from = " FROM health_sleep n WHERE user_id=$1 AND calendar_date=$2"
	if lock {
		query += "NULL::jsonb" + from + " FOR UPDATE"
	} else {
		query += "to_jsonb(n)" + from
	}
	var deep, rem int
	var stored []byte
	err := tx.QueryRow(ctx, query, s.UserID, s.CalendarDate, s.DeepSeconds, s.RemSeconds).Scan(&deep, &rem, &stored)
	switch {
	case errors.Is(err, pgx.ErrNoRows) && withTimes:
		if s.DeepSeconds != nil {
			deep = *s.DeepSeconds
		}
		if s.RemSeconds != nil {
			rem = *s.RemSeconds
		}
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrIncompleteSleep
	case err != nil:
		return nil, err
	}
	light, err := LightSleepSeconds(total, deep, rem)
	if err != nil {
		return nil, err
	}
	s.LightSeconds = &light
	return stored, nil
}

// --- health_snapshots ---

var hrvSnapshotStatement = newHealthStatement("health_snapshots", `user_id, measured_at_utc, rmssd_ms, sdrr_ms,
			avg_heart_rate_bpm, spo2_pct, respiration_brpm, stress_level, title,
			time_of_day, source_type, extra_data`)

func (db *DB) UpsertHealthHRVSnapshot(ctx context.Context, s *model.HealthHRVSnapshot) error {
	return writeHRVSnapshot(ctx, db.Pool, s)
}

func (db *DB) UpsertHealthHRVSnapshotTx(ctx context.Context, tx pgx.Tx, s *model.HealthHRVSnapshot) error {
	return writeHRVSnapshot(ctx, tx, s)
}

func writeHRVSnapshot(ctx context.Context, tx healthWriter, s *model.HealthHRVSnapshot) error {
	return writeHealth(ctx, tx, hrvSnapshotStatement.upsertFor(&s.Origin), s.SourceType, &s.Origin, s, hrvSnapshotArgs(s)...)
}

func CheckHealthHRVSnapshot(ctx context.Context, tx pgx.Tx, s *model.HealthHRVSnapshot) error {
	return checkHealthMerge(ctx, tx, hrvSnapshotStatement.check, hrvSnapshotArgs(s)...)
}

func hrvSnapshotArgs(s *model.HealthHRVSnapshot) []any {
	return []any{s.UserID, s.MeasuredAtUTC, s.RmssdMS, s.SdrrMS,
		s.AvgHeartRateBPM, s.SpO2Pct, s.RespirationBRPM, s.StressLevel, s.Title,
		s.TimeOfDay, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin)}
}

// --- health_weight_entries ---

var weightEntryStatement = newHealthStatement("health_weight_entries", `user_id, measured_at_utc, weight_g, bmi, body_fat_pct, muscle_mass_g, bone_mass_g,
			source_type, extra_data,
			percent_hydration, visceral_fat_mass_g, basal_met, active_met,
			physique_rating, metabolic_age, visceral_fat_rating,
			subcutaneous_fat_pct, protein_pct, skeletal_muscle_pct, lean_body_mass_g, total_body_water_l`)

func (db *DB) UpsertHealthWeightEntry(ctx context.Context, s *model.HealthWeightEntry) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return db.UpsertHealthWeightEntryTx(ctx, tx, s) })
}

func (db *DB) UpsertHealthWeightEntryTx(ctx context.Context, tx pgx.Tx, s *model.HealthWeightEntry) error {
	// Of a day without a time there is one weight, so an earlier row is the same one
	// even if the platform has corrected the value since.
	dayOnly := s.Origin.LegacyKey != ""
	if err := reconcileMeasurement(ctx, tx, weightEntryStatement, s.UserID, s.SourceType, s.MeasuredAtUTC, s.Origin, "(weight_g=$5 OR $6)", s.WeightG, dayOnly); err != nil {
		return err
	}
	return writeHealth(ctx, tx, weightEntryStatement.upsertFor(&s.Origin), s.SourceType, &s.Origin, s, weightEntryArgs(s)...)
}

func CheckHealthWeightEntry(ctx context.Context, tx pgx.Tx, s *model.HealthWeightEntry) error {
	return checkHealthMerge(ctx, tx, weightEntryStatement.check, weightEntryArgs(s)...)
}

func weightEntryArgs(s *model.HealthWeightEntry) []any {
	return []any{s.UserID, s.MeasuredAtUTC, s.WeightG, s.BMI, s.BodyFatPct, s.MuscleMassG, s.BoneMassG,
		s.SourceType, s.ExtraData,
		s.PercentHydration, s.VisceralFatMassG, s.BasalMet, s.ActiveMet,
		s.PhysiqueRating, s.MetabolicAge, s.VisceralFatRating,
		s.SubcutaneousFatPct, s.ProteinPct, s.SkeletalMusclePct, s.LeanBodyMassG, s.TotalBodyWaterL, healthMetadata(s.SourceType, &s.Origin)}
}

// --- health_readiness_scores ---

var readinessScoreStatement = newHealthStatement("health_readiness_scores", `user_id, calendar_date, score, level, sleep_score, hrv_weekly_avg_ms, recovery_time_min,
			acwr_pct, hrv_factor_pct, sleep_history_factor_pct, stress_history_factor_pct,
			recovery_time_factor_pct, source_type, extra_data`)

func (db *DB) UpsertHealthReadinessScore(ctx context.Context, s *model.HealthReadinessScore) error {
	return writeHealth(ctx, db.Pool, readinessScoreStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.Score, s.Level, s.SleepScore, s.HRVWeeklyAvgMS, s.RecoveryTimeMin,
		s.AcwrPct, s.HRVFactorPct, s.SleepHistoryFactorPct, s.StressHistoryFactorPct,
		s.RecoveryTimeFactorPct, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin))
}

// --- health_training_load ---

var trainingLoadStatement = newHealthStatement("health_training_load", `user_id, calendar_date, atl_acute, ctl_chronic, acwr_pct, acwr_status, source_type, extra_data`)

func (db *DB) UpsertHealthTrainingLoad(ctx context.Context, s *model.HealthTrainingLoad) error {
	return writeHealth(ctx, db.Pool, trainingLoadStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.ATLAcute, s.CTLChronic, s.AcwrPct, s.AcwrStatus, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin))
}

// --- health_stress_snapshots ---

var stressSnapshotStatement = newHealthStatement("health_stress_snapshots", `user_id, measured_at_utc, stress_level, source_type, extra_data`)

func (db *DB) UpsertHealthStressSnapshot(ctx context.Context, s *model.HealthStressSnapshot) error {
	return writeHealth(ctx, db.Pool, stressSnapshotStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.StressLevel, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin))
}

// --- health_spo2_snapshots ---

var spO2SnapshotStatement = newHealthStatement("health_spo2_snapshots", `user_id, measured_at_utc, spo2_pct, source_type, extra_data, confidence`)

func (db *DB) UpsertHealthSpO2Snapshot(ctx context.Context, s *model.HealthSpO2Snapshot) error {
	return writeHealth(ctx, db.Pool, spO2SnapshotStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.SpO2Pct, s.SourceType, s.ExtraData, s.Confidence, healthMetadata(s.SourceType, &s.Origin))
}

// --- health_blood_pressure ---

var bloodPressureStatement = newHealthStatement("health_blood_pressure", `user_id, measured_at_utc, systolic, diastolic, pulse, source_type, extra_data`)

func (db *DB) UpsertHealthBloodPressure(ctx context.Context, s *model.HealthBloodPressure) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return db.UpsertHealthBloodPressureTx(ctx, tx, s) })
}

func (db *DB) UpsertHealthBloodPressureTx(ctx context.Context, tx pgx.Tx, s *model.HealthBloodPressure) error {
	if err := reconcileMeasurement(ctx, tx, bloodPressureStatement, s.UserID, s.SourceType, s.MeasuredAtUTC, s.Origin,
		"systolic=$5 AND diastolic=$6 AND pulse IS NOT DISTINCT FROM $7", s.Systolic, s.Diastolic, s.Pulse); err != nil {
		return err
	}
	return writeHealth(ctx, tx, bloodPressureStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.Systolic, s.Diastolic, s.Pulse, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin))
}

// --- health_fitness_age ---

var fitnessAgeStatement = newHealthStatement("health_fitness_age", `user_id, calendar_date, fitness_age, source_type, extra_data`)

func (db *DB) UpsertHealthFitnessAge(ctx context.Context, s *model.HealthFitnessAge) error {
	return writeHealth(ctx, db.Pool, fitnessAgeStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.FitnessAge, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, &s.Origin))
}

// --- GetHealthOverview ---

// GetHealthOverview returns the most recent value of every health metric for
// a user. All of them come from one account-bound snapshot.
func (db *DB) GetHealthOverview(ctx context.Context, userID string) (*model.HealthOverview, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) (*model.HealthOverview, error) { return healthOverview(ctx, r) })
}

func healthOverview(ctx context.Context, r *healthRead) (*model.HealthOverview, error) {
	overview := &model.HealthOverview{}
	var err error

	if overview.LatestDailySummary, err = latestHealth(ctx, r, dailySummaryRecords); err != nil {
		return nil, fmt.Errorf("overview daily summary: %w", err)
	}
	if overview.LatestSleep, err = latestHealth(ctx, r, sleepRecords); err != nil {
		return nil, fmt.Errorf("overview sleep: %w", err)
	}
	if overview.LatestHRV, err = latestHealthHRV(ctx, r); err != nil {
		return nil, fmt.Errorf("overview hrv: %w", err)
	}
	if overview.LatestWeight, err = latestHealth(ctx, r, weightRecords); err != nil {
		return nil, fmt.Errorf("overview weight: %w", err)
	}
	if overview.LatestReadiness, err = latestHealth(ctx, r, readinessRecords); err != nil {
		return nil, fmt.Errorf("overview readiness: %w", err)
	}
	if overview.LatestTrainingLoad, err = latestHealth(ctx, r, trainingLoadRecords); err != nil {
		return nil, fmt.Errorf("overview training load: %w", err)
	}
	if overview.LatestStress, err = latestHealth(ctx, r, stressRecords); err != nil {
		return nil, fmt.Errorf("overview stress: %w", err)
	}
	if overview.LatestSpO2, err = latestHealth(ctx, r, spO2Records); err != nil {
		return nil, fmt.Errorf("overview spo2: %w", err)
	}
	if overview.LatestBloodPressure, err = latestHealth(ctx, r, bloodPressureRecords); err != nil {
		return nil, fmt.Errorf("overview blood pressure: %w", err)
	}
	if overview.LatestFitnessAge, err = latestHealth(ctx, r, fitnessAgeRecords); err != nil {
		return nil, fmt.Errorf("overview fitness age: %w", err)
	}

	return overview, nil
}

// UpsertHealthHRVNightValuesBatch stores 5-minute RMSSD values of a night. Of
// two values for one instant the higher one counts, as in merge_health_metrics.
// The day may be missing on rows from earlier imports and is added here.
func (db *DB) UpsertHealthHRVNightValuesBatch(ctx context.Context, userID string, values []model.HealthHRVNightValue) error {
	if len(values) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, v := range values {
		batch.Queue(`
			INSERT INTO health_hrv_night_values AS stored (user_id, ts, rmssd_ms, source_type, calendar_date)
			VALUES ($1, $2, $3, $4, NULLIF($5, '')::date)
			ON CONFLICT (user_id, ts) DO UPDATE SET
				rmssd_ms = GREATEST(stored.rmssd_ms, EXCLUDED.rmssd_ms),
				calendar_date = GREATEST(stored.calendar_date, EXCLUDED.calendar_date)
			WHERE stored.rmssd_ms < EXCLUDED.rmssd_ms
			   OR stored.calendar_date IS DISTINCT FROM GREATEST(stored.calendar_date, EXCLUDED.calendar_date)
		`, userID, v.TS, v.RmssdMS, v.SourceType, v.CalendarDate)
	}
	return db.Pool.SendBatch(ctx, batch).Close()
}

// HealthContext contains health data from the night/morning before an activity.
type HealthContext struct {
	SleepDurationMin *int     `json:"sleep_duration_min,omitempty"`
	SleepScore       *int     `json:"sleep_score,omitempty"`
	DeepSleepMin     *int     `json:"deep_sleep_min,omitempty"`
	RemSleepMin      *int     `json:"rem_sleep_min,omitempty"`
	HrvRmssd         *float64 `json:"hrv_rmssd,omitempty"`
	HrvMeasuredAt    *string  `json:"hrv_measured_at,omitempty"` // missing if only the day is known
	RestingHR        *int     `json:"resting_hr,omitempty"`
}

// wholeMinutes converts seconds to minutes, rounded down.
func wholeMinutes(seconds *int) *int {
	if seconds == nil {
		return nil
	}
	return new(*seconds / 60)
}

// GetHealthContextForActivity returns health context (sleep, HRV, resting HR)
// from the night/morning before the start of the user's activity, nil if there
// is none, and ErrActivityNotFound for an activity that is not the user's. The
// activity, the profile and the health values come from one account-bound
// snapshot.
func (db *DB) GetHealthContextForActivity(ctx context.Context, userID, activityID string) (*HealthContext, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) (*HealthContext, error) { return healthContextOfActivity(ctx, r, activityID) })
}

func healthContextOfActivity(ctx context.Context, r *healthRead, activityID string) (*HealthContext, error) {
	// The activity comes first: another account's or an unknown one is not
	// found, whatever the state of the profile.
	var startedAt time.Time
	var recordedZone *string
	err := r.tx.QueryRow(ctx, `SELECT started_at, timezone FROM public.activities WHERE id = $1 AND user_id = $2`,
		activityID, r.userID).Scan(&startedAt, &recordedZone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrActivityNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read activity of the health context: %w", err)
	}
	profile, err := r.accountProfile(ctx)
	if err != nil {
		return nil, err
	}
	activityDate, err := activityDayIn(ctx, r.tx, startedAt, recordedZone, profile.StoredTimeZone)
	if err != nil {
		return nil, err
	}
	day, err := time.Parse(time.DateOnly, activityDate)
	if err != nil {
		return nil, err
	}
	prevDate := day.AddDate(0, 0, -1).Format(time.DateOnly)
	hc := &HealthContext{}

	// Sleep: the night of activityDate, else the one before.
	nights, err := sleepRecords.between(ctx, r.tx, requestAccountProfile{}, r.userID, prevDate, activityDate)
	if err != nil {
		return nil, err
	}
	if len(nights) > 0 {
		night := nights[len(nights)-1]
		hc.SleepDurationMin = wholeMinutes(night.SleepSeconds)
		hc.SleepScore = night.ScoreOverall
		hc.DeepSleepMin = wholeMinutes(night.DeepSeconds)
		hc.RemSleepMin = wholeMinutes(night.RemSeconds)
	}

	// HRV: value of the day from readings before the activity start, else of
	// the previous day.
	days, err := HRVDays(ctx, r.tx, r.userID, prevDate, activityDate, profile.TimeZone, &startedAt)
	if err != nil {
		return nil, err
	}
	for _, d := range slices.Backward(days) {
		if d.RmssdMS != nil {
			hc.HrvRmssd = d.RmssdMS
			dayOnly, err := d.dayOnly(ctx, r.tx, r.userID)
			if err != nil {
				return nil, err
			}
			if !dayOnly {
				hc.HrvMeasuredAt = new(d.MeasuredAtUTC.UTC().Format(time.RFC3339))
			}
			break
		}
	}

	// Resting HR from daily summary on activity date.
	err = r.tx.QueryRow(ctx, `
		SELECT resting_heart_rate
		FROM health_daily_summary
		WHERE user_id = $1
		  AND calendar_date = $2::date
	`, r.userID, activityDate).Scan(&hc.RestingHR)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("get resting heart rate of the activity day: %w", err)
	}

	if hc.SleepDurationMin == nil && hc.SleepScore == nil && hc.HrvRmssd == nil && hc.RestingHR == nil {
		return nil, nil
	}
	return hc, nil
}
