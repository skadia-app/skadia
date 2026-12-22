package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// --- health_daily_summary ---

var dailySummaryStatement = newHealthStatement("health_daily_summary", `user_id, calendar_date, total_steps, step_goal, total_distance_m,
			active_seconds, highly_active_seconds, resting_heart_rate, resting_heart_rate_7d_avg,
			min_heart_rate, max_heart_rate,
			total_calories, active_calories, bmr_calories, stress_avg, body_battery_min, body_battery_max,
			hydration_ml, hydration_goal_ml, source_type, extra_data`)

func (db *DB) UpsertHealthDailySummary(ctx context.Context, s *model.HealthDailySummary) error {
	return writeHealth(ctx, db.Pool, dailySummaryStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.TotalSteps, s.StepGoal, s.TotalDistanceM,
		s.ActiveSeconds, s.HighlyActiveSeconds, s.RestingHeartRate, s.RestingHeartRate7dAvg,
		s.MinHeartRate, s.MaxHeartRate,
		s.TotalCalories, s.ActiveCalories, s.BmrCalories, s.StressAvg, s.BodyBatteryMin, s.BodyBatteryMax,
		s.HydrationML, s.HydrationGoalML, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, s.CalendarDate, &s.Origin))
}

func (db *DB) GetHealthDailySummaries(ctx context.Context, userID, from, to string) ([]model.HealthDailySummary, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, calendar_date, total_steps, step_goal, total_distance_m,
		       active_seconds, highly_active_seconds, resting_heart_rate, resting_heart_rate_7d_avg,
		       min_heart_rate, max_heart_rate,
		       total_calories, active_calories, bmr_calories, stress_avg, body_battery_min, body_battery_max,
		       hydration_ml, hydration_goal_ml, source_type, extra_data, created_at
		FROM health_daily_summary
		WHERE user_id = $1 AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health daily summaries: %w", err)
	}
	defer rows.Close()

	var results []model.HealthDailySummary
	for rows.Next() {
		var s model.HealthDailySummary
		var calDate time.Time
		if err := rows.Scan(
			&s.UserID, &calDate, &s.TotalSteps, &s.StepGoal, &s.TotalDistanceM,
			&s.ActiveSeconds, &s.HighlyActiveSeconds, &s.RestingHeartRate, &s.RestingHeartRate7dAvg,
			&s.MinHeartRate, &s.MaxHeartRate,
			&s.TotalCalories, &s.ActiveCalories, &s.BmrCalories, &s.StressAvg, &s.BodyBatteryMin, &s.BodyBatteryMax,
			&s.HydrationML, &s.HydrationGoalML, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health daily summary: %w", err)
		}
		s.CalendarDate = calDate.Format("2006-01-02")
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthDailySummary(ctx context.Context, userID string) (*model.HealthDailySummary, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, calendar_date, total_steps, step_goal, total_distance_m,
		       active_seconds, highly_active_seconds, resting_heart_rate, resting_heart_rate_7d_avg,
		       min_heart_rate, max_heart_rate,
		       total_calories, active_calories, bmr_calories, stress_avg, body_battery_min, body_battery_max,
		       hydration_ml, hydration_goal_ml, source_type, extra_data, created_at
		FROM health_daily_summary
		WHERE user_id = $1
		ORDER BY calendar_date DESC
		LIMIT 1
	`, userID)
	var s model.HealthDailySummary
	var calDate time.Time
	err := row.Scan(
		&s.UserID, &calDate, &s.TotalSteps, &s.StepGoal, &s.TotalDistanceM,
		&s.ActiveSeconds, &s.HighlyActiveSeconds, &s.RestingHeartRate, &s.RestingHeartRate7dAvg,
		&s.MinHeartRate, &s.MaxHeartRate,
		&s.TotalCalories, &s.ActiveCalories, &s.BmrCalories, &s.StressAvg, &s.BodyBatteryMin, &s.BodyBatteryMax,
		&s.HydrationML, &s.HydrationGoalML, &s.SourceType, &s.ExtraData, &s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health daily summary: %w", err)
	}
	s.CalendarDate = calDate.Format("2006-01-02")
	return &s, nil
}

// --- health_sleep ---

func (db *DB) UpsertHealthSleep(ctx context.Context, s *model.HealthSleep) error {
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO health_sleep (
			user_id, calendar_date, sleep_start_utc, sleep_end_utc,
			deep_seconds, light_seconds, rem_seconds, awake_seconds,
			score_overall, score_quality, score_duration, score_deep, score_rem,
			respiration_avg, awake_count, restless_moments, avg_sleep_stress,
			source_type, extra_data,
			score_light, score_awake_time, score_awakenings, score_combined_awake,
			score_restlessness, score_interruptions, score_recovery
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
			$11, $12, $13, $14, $15, $16, $17, $18, $19,
			$20, $21, $22, $23, $24, $25, $26
		)
		ON CONFLICT (user_id, calendar_date) DO UPDATE SET
			sleep_start_utc      = COALESCE(EXCLUDED.sleep_start_utc,      health_sleep.sleep_start_utc),
			sleep_end_utc        = COALESCE(EXCLUDED.sleep_end_utc,        health_sleep.sleep_end_utc),
			deep_seconds         = COALESCE(EXCLUDED.deep_seconds,         health_sleep.deep_seconds),
			light_seconds        = COALESCE(EXCLUDED.light_seconds,        health_sleep.light_seconds),
			rem_seconds          = COALESCE(EXCLUDED.rem_seconds,          health_sleep.rem_seconds),
			awake_seconds        = COALESCE(EXCLUDED.awake_seconds,        health_sleep.awake_seconds),
			score_overall        = COALESCE(EXCLUDED.score_overall,        health_sleep.score_overall),
			score_quality        = COALESCE(EXCLUDED.score_quality,        health_sleep.score_quality),
			score_duration       = COALESCE(EXCLUDED.score_duration,       health_sleep.score_duration),
			score_deep           = COALESCE(EXCLUDED.score_deep,           health_sleep.score_deep),
			score_rem            = COALESCE(EXCLUDED.score_rem,            health_sleep.score_rem),
			respiration_avg      = COALESCE(EXCLUDED.respiration_avg,      health_sleep.respiration_avg),
			awake_count          = COALESCE(EXCLUDED.awake_count,          health_sleep.awake_count),
			restless_moments     = COALESCE(EXCLUDED.restless_moments,     health_sleep.restless_moments),
			avg_sleep_stress     = COALESCE(EXCLUDED.avg_sleep_stress,     health_sleep.avg_sleep_stress),
			score_light          = COALESCE(EXCLUDED.score_light,          health_sleep.score_light),
			score_awake_time     = COALESCE(EXCLUDED.score_awake_time,     health_sleep.score_awake_time),
			score_awakenings     = COALESCE(EXCLUDED.score_awakenings,     health_sleep.score_awakenings),
			score_combined_awake = COALESCE(EXCLUDED.score_combined_awake, health_sleep.score_combined_awake),
			score_restlessness   = COALESCE(EXCLUDED.score_restlessness,   health_sleep.score_restlessness),
			score_interruptions  = COALESCE(EXCLUDED.score_interruptions,  health_sleep.score_interruptions),
			score_recovery       = COALESCE(EXCLUDED.score_recovery,       health_sleep.score_recovery),
			source_type          = CASE
						WHEN source_type_priority(EXCLUDED.source_type) >= source_type_priority(health_sleep.source_type)
						THEN EXCLUDED.source_type
						ELSE health_sleep.source_type
					END
	`, s.UserID, s.CalendarDate, s.SleepStartUTC, s.SleepEndUTC,
		s.DeepSeconds, s.LightSeconds, s.RemSeconds, s.AwakeSeconds,
		s.ScoreOverall, s.ScoreQuality, s.ScoreDuration, s.ScoreDeep, s.ScoreRem,
		s.RespirationAvg, s.AwakeCount, s.RestlessMoments, s.AvgSleepStress,
		s.SourceType, s.ExtraData,
		s.ScoreLight, s.ScoreAwakeTime, s.ScoreAwakenings, s.ScoreCombinedAwake,
		s.ScoreRestlessness, s.ScoreInterruptions, s.ScoreRecovery)
	return err
}

func (db *DB) GetHealthSleep(ctx context.Context, userID, from, to string) ([]model.HealthSleep, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, calendar_date, sleep_start_utc, sleep_end_utc,
		       deep_seconds, light_seconds, rem_seconds, awake_seconds,
		       score_overall, score_quality, score_duration, score_deep, score_rem,
		       respiration_avg, awake_count, restless_moments, avg_sleep_stress,
		       source_type, extra_data,
		       score_light, score_awake_time, score_awakenings, score_combined_awake,
		       score_restlessness, score_interruptions, score_recovery,
		       created_at
		FROM health_sleep
		WHERE user_id = $1 AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health sleep: %w", err)
	}
	defer rows.Close()

	var results []model.HealthSleep
	for rows.Next() {
		var s model.HealthSleep
		var calDate time.Time
		if err := rows.Scan(
			&s.UserID, &calDate, &s.SleepStartUTC, &s.SleepEndUTC,
			&s.DeepSeconds, &s.LightSeconds, &s.RemSeconds, &s.AwakeSeconds,
			&s.ScoreOverall, &s.ScoreQuality, &s.ScoreDuration, &s.ScoreDeep, &s.ScoreRem,
			&s.RespirationAvg, &s.AwakeCount, &s.RestlessMoments, &s.AvgSleepStress,
			&s.SourceType, &s.ExtraData,
			&s.ScoreLight, &s.ScoreAwakeTime, &s.ScoreAwakenings, &s.ScoreCombinedAwake,
			&s.ScoreRestlessness, &s.ScoreInterruptions, &s.ScoreRecovery,
			&s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health sleep: %w", err)
		}
		s.CalendarDate = calDate.Format("2006-01-02")
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) UpsertHealthSleepTx(ctx context.Context, tx pgx.Tx, s *model.HealthSleep) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO health_sleep (user_id, calendar_date, deep_seconds, light_seconds, rem_seconds, source_type)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id, calendar_date) DO UPDATE SET
			deep_seconds  = COALESCE(EXCLUDED.deep_seconds, health_sleep.deep_seconds),
			light_seconds = COALESCE(EXCLUDED.light_seconds, health_sleep.light_seconds),
			rem_seconds   = COALESCE(EXCLUDED.rem_seconds, health_sleep.rem_seconds),
			source_type   = EXCLUDED.source_type`,
		s.UserID, s.CalendarDate, s.DeepSeconds, s.LightSeconds, s.RemSeconds, s.SourceType)
	if err != nil {
		return fmt.Errorf("upsert health sleep tx: %w", err)
	}
	return nil
}

func (db *DB) GetLatestHealthSleep(ctx context.Context, userID string) (*model.HealthSleep, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, calendar_date, sleep_start_utc, sleep_end_utc,
		       deep_seconds, light_seconds, rem_seconds, awake_seconds,
		       score_overall, score_quality, score_duration, score_deep, score_rem,
		       respiration_avg, awake_count, restless_moments, avg_sleep_stress,
		       source_type, extra_data,
		       score_light, score_awake_time, score_awakenings, score_combined_awake,
		       score_restlessness, score_interruptions, score_recovery,
		       created_at
		FROM health_sleep
		WHERE user_id = $1
		ORDER BY calendar_date DESC
		LIMIT 1
	`, userID)
	var s model.HealthSleep
	var calDate time.Time
	err := row.Scan(
		&s.UserID, &calDate, &s.SleepStartUTC, &s.SleepEndUTC,
		&s.DeepSeconds, &s.LightSeconds, &s.RemSeconds, &s.AwakeSeconds,
		&s.ScoreOverall, &s.ScoreQuality, &s.ScoreDuration, &s.ScoreDeep, &s.ScoreRem,
		&s.RespirationAvg, &s.AwakeCount, &s.RestlessMoments, &s.AvgSleepStress,
		&s.SourceType, &s.ExtraData,
		&s.ScoreLight, &s.ScoreAwakeTime, &s.ScoreAwakenings, &s.ScoreCombinedAwake,
		&s.ScoreRestlessness, &s.ScoreInterruptions, &s.ScoreRecovery,
		&s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health sleep: %w", err)
	}
	s.CalendarDate = calDate.Format("2006-01-02")
	return &s, nil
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
	return writeHealth(ctx, tx, hrvSnapshotStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.RmssdMS, s.SdrrMS,
		s.AvgHeartRateBPM, s.SpO2Pct, s.RespirationBRPM, s.StressLevel, s.Title,
		s.TimeOfDay, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, "", &s.Origin))
}

// GetHealthHRV returns HRV snapshots for the given time range.
//
// Data source strategy:
//  1. health_snapshots — real per-measurement snapshots (Garmin HRV Status / wellness
//     activities). Sparse: only exists when the watch performed an HRV measurement.
//  2. health_readiness_scores.hrv_weekly_avg_ms — daily rolling-7-day average imported
//     from TrainingReadinessDTO. Dense (one row per day). Used as a synthetic daily
//     snapshot when no real snapshot exists for that calendar day.
//
// The UNION ensures the frontend HRV chart always has data even when explicit HRV Status
// measurements are absent (which is the common case for most Garmin devices).
func (db *DB) GetHealthHRV(ctx context.Context, userID, from, to string) ([]model.HealthHRVSnapshot, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, measured_at_utc, rmssd_ms, sdrr_ms,
		       avg_heart_rate_bpm, spo2_pct, respiration_brpm, stress_level, title,
		       time_of_day, source_type, extra_data, created_at
		FROM health_snapshots
		WHERE user_id = $1 AND measured_at_utc BETWEEN $2::timestamptz AND $3::timestamptz

		UNION ALL

		-- Fill in days without a real snapshot from the daily readiness rolling average.
		SELECT
			r.user_id,
			r.calendar_date::timestamptz  AS measured_at_utc,
			r.hrv_weekly_avg_ms           AS rmssd_ms,
			NULL::double precision         AS sdrr_ms,
			NULL::smallint                 AS avg_heart_rate_bpm,
			NULL::smallint                 AS spo2_pct,
			NULL::smallint                 AS respiration_brpm,
			NULL::smallint                 AS stress_level,
			NULL::text                     AS title,
			'daily_avg'                    AS time_of_day,
			r.source_type,
			NULL::jsonb                    AS extra_data,
			r.created_at
		FROM health_readiness_scores r
		WHERE r.user_id = $1
		  AND r.hrv_weekly_avg_ms IS NOT NULL
		  AND r.calendar_date BETWEEN $2::date AND $3::date
		  -- Exclude dates already covered by a real snapshot.
		  AND NOT EXISTS (
			SELECT 1 FROM health_snapshots h
			WHERE h.user_id = r.user_id
			  AND h.measured_at_utc::date = r.calendar_date
		  )

		ORDER BY measured_at_utc ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health hrv: %w", err)
	}
	defer rows.Close()

	var results []model.HealthHRVSnapshot
	for rows.Next() {
		var s model.HealthHRVSnapshot
		if err := rows.Scan(
			&s.UserID, &s.MeasuredAtUTC, &s.RmssdMS, &s.SdrrMS,
			&s.AvgHeartRateBPM, &s.SpO2Pct, &s.RespirationBRPM, &s.StressLevel, &s.Title,
			&s.TimeOfDay, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health hrv: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthHRV(ctx context.Context, userID string) (*model.HealthHRVSnapshot, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, measured_at_utc, rmssd_ms, sdrr_ms,
		       avg_heart_rate_bpm, spo2_pct, respiration_brpm, stress_level, title,
		       time_of_day, source_type, extra_data, created_at
		FROM health_snapshots
		WHERE user_id = $1
		ORDER BY measured_at_utc DESC
		LIMIT 1
	`, userID)
	var s model.HealthHRVSnapshot
	err := row.Scan(&s.UserID, &s.MeasuredAtUTC, &s.RmssdMS, &s.SdrrMS,
		&s.AvgHeartRateBPM, &s.SpO2Pct, &s.RespirationBRPM, &s.StressLevel, &s.Title,
		&s.TimeOfDay, &s.SourceType, &s.ExtraData, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health hrv: %w", err)
	}
	return &s, nil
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

	return writeHealth(ctx, tx, weightEntryStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.WeightG, s.BMI, s.BodyFatPct, s.MuscleMassG, s.BoneMassG,
		s.SourceType, s.ExtraData,
		s.PercentHydration, s.VisceralFatMassG, s.BasalMet, s.ActiveMet,
		s.PhysiqueRating, s.MetabolicAge, s.VisceralFatRating,
		s.SubcutaneousFatPct, s.ProteinPct, s.SkeletalMusclePct, s.LeanBodyMassG, s.TotalBodyWaterL, healthMetadata(s.SourceType, "", &s.Origin))
}

func (db *DB) GetHealthWeight(ctx context.Context, userID, from, to string) ([]model.HealthWeightEntry, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, measured_at_utc, weight_g, bmi, body_fat_pct, muscle_mass_g, bone_mass_g,
		       source_type, extra_data,
		       percent_hydration, visceral_fat_mass_g, basal_met, active_met,
		       physique_rating, metabolic_age, visceral_fat_rating,
		       subcutaneous_fat_pct, protein_pct, skeletal_muscle_pct, lean_body_mass_g, total_body_water_l,
		       created_at
		FROM health_weight_entries
		WHERE user_id = $1 AND measured_at_utc BETWEEN $2::timestamptz AND $3::timestamptz
		ORDER BY measured_at_utc ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health weight: %w", err)
	}
	defer rows.Close()

	var results []model.HealthWeightEntry
	for rows.Next() {
		var s model.HealthWeightEntry
		if err := rows.Scan(
			&s.UserID, &s.MeasuredAtUTC, &s.WeightG, &s.BMI, &s.BodyFatPct, &s.MuscleMassG, &s.BoneMassG,
			&s.SourceType, &s.ExtraData,
			&s.PercentHydration, &s.VisceralFatMassG, &s.BasalMet, &s.ActiveMet,
			&s.PhysiqueRating, &s.MetabolicAge, &s.VisceralFatRating,
			&s.SubcutaneousFatPct, &s.ProteinPct, &s.SkeletalMusclePct, &s.LeanBodyMassG, &s.TotalBodyWaterL,
			&s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health weight: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthWeight(ctx context.Context, userID string) (*model.HealthWeightEntry, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, measured_at_utc, weight_g, bmi, body_fat_pct, muscle_mass_g, bone_mass_g,
		       source_type, extra_data,
		       percent_hydration, visceral_fat_mass_g, basal_met, active_met,
		       physique_rating, metabolic_age, visceral_fat_rating,
		       subcutaneous_fat_pct, protein_pct, skeletal_muscle_pct, lean_body_mass_g, total_body_water_l,
		       created_at
		FROM health_weight_entries
		WHERE user_id = $1
		ORDER BY measured_at_utc DESC
		LIMIT 1
	`, userID)
	var s model.HealthWeightEntry
	err := row.Scan(
		&s.UserID, &s.MeasuredAtUTC, &s.WeightG, &s.BMI, &s.BodyFatPct, &s.MuscleMassG, &s.BoneMassG,
		&s.SourceType, &s.ExtraData,
		&s.PercentHydration, &s.VisceralFatMassG, &s.BasalMet, &s.ActiveMet,
		&s.PhysiqueRating, &s.MetabolicAge, &s.VisceralFatRating,
		&s.SubcutaneousFatPct, &s.ProteinPct, &s.SkeletalMusclePct, &s.LeanBodyMassG, &s.TotalBodyWaterL,
		&s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health weight: %w", err)
	}
	return &s, nil
}

// --- health_readiness_scores ---

var readinessScoreStatement = newHealthStatement("health_readiness_scores", `user_id, calendar_date, score, level, sleep_score, hrv_weekly_avg_ms, recovery_time_min,
			acwr_pct, hrv_factor_pct, sleep_history_factor_pct, stress_history_factor_pct,
			recovery_time_factor_pct, source_type, extra_data`)

func (db *DB) UpsertHealthReadinessScore(ctx context.Context, s *model.HealthReadinessScore) error {
	return writeHealth(ctx, db.Pool, readinessScoreStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.Score, s.Level, s.SleepScore, s.HRVWeeklyAvgMS, s.RecoveryTimeMin,
		s.AcwrPct, s.HRVFactorPct, s.SleepHistoryFactorPct, s.StressHistoryFactorPct,
		s.RecoveryTimeFactorPct, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, s.CalendarDate, &s.Origin))
}

func (db *DB) GetHealthReadiness(ctx context.Context, userID, from, to string) ([]model.HealthReadinessScore, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, calendar_date, score, level, sleep_score, hrv_weekly_avg_ms, recovery_time_min,
		       acwr_pct, hrv_factor_pct, sleep_history_factor_pct, stress_history_factor_pct,
		       recovery_time_factor_pct, source_type, extra_data, created_at
		FROM health_readiness_scores
		WHERE user_id = $1 AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health readiness: %w", err)
	}
	defer rows.Close()

	var results []model.HealthReadinessScore
	for rows.Next() {
		var s model.HealthReadinessScore
		var calDate time.Time
		if err := rows.Scan(
			&s.UserID, &calDate, &s.Score, &s.Level, &s.SleepScore, &s.HRVWeeklyAvgMS, &s.RecoveryTimeMin,
			&s.AcwrPct, &s.HRVFactorPct, &s.SleepHistoryFactorPct, &s.StressHistoryFactorPct,
			&s.RecoveryTimeFactorPct, &s.SourceType, &s.ExtraData, &s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health readiness: %w", err)
		}
		s.CalendarDate = calDate.Format("2006-01-02")
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthReadiness(ctx context.Context, userID string) (*model.HealthReadinessScore, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, calendar_date, score, level, sleep_score, hrv_weekly_avg_ms, recovery_time_min,
		       acwr_pct, hrv_factor_pct, sleep_history_factor_pct, stress_history_factor_pct,
		       recovery_time_factor_pct, source_type, extra_data, created_at
		FROM health_readiness_scores
		WHERE user_id = $1
		ORDER BY calendar_date DESC
		LIMIT 1
	`, userID)
	var s model.HealthReadinessScore
	var calDate time.Time
	err := row.Scan(
		&s.UserID, &calDate, &s.Score, &s.Level, &s.SleepScore, &s.HRVWeeklyAvgMS, &s.RecoveryTimeMin,
		&s.AcwrPct, &s.HRVFactorPct, &s.SleepHistoryFactorPct, &s.StressHistoryFactorPct,
		&s.RecoveryTimeFactorPct, &s.SourceType, &s.ExtraData, &s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health readiness: %w", err)
	}
	s.CalendarDate = calDate.Format("2006-01-02")
	return &s, nil
}

// --- health_training_load ---

var trainingLoadStatement = newHealthStatement("health_training_load", `user_id, calendar_date, atl_acute, ctl_chronic, acwr_pct, acwr_status, source_type, extra_data`)

func (db *DB) UpsertHealthTrainingLoad(ctx context.Context, s *model.HealthTrainingLoad) error {
	return writeHealth(ctx, db.Pool, trainingLoadStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.ATLAcute, s.CTLChronic, s.AcwrPct, s.AcwrStatus, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, s.CalendarDate, &s.Origin))
}

func (db *DB) GetHealthTrainingLoad(ctx context.Context, userID, from, to string) ([]model.HealthTrainingLoad, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, calendar_date, atl_acute, ctl_chronic, acwr_pct, acwr_status,
		       source_type, extra_data, created_at
		FROM health_training_load
		WHERE user_id = $1 AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health training load: %w", err)
	}
	defer rows.Close()

	var results []model.HealthTrainingLoad
	for rows.Next() {
		var s model.HealthTrainingLoad
		var calDate time.Time
		if err := rows.Scan(
			&s.UserID, &calDate, &s.ATLAcute, &s.CTLChronic, &s.AcwrPct, &s.AcwrStatus,
			&s.SourceType, &s.ExtraData, &s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health training load: %w", err)
		}
		s.CalendarDate = calDate.Format("2006-01-02")
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthTrainingLoad(ctx context.Context, userID string) (*model.HealthTrainingLoad, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, calendar_date, atl_acute, ctl_chronic, acwr_pct, acwr_status,
		       source_type, extra_data, created_at
		FROM health_training_load
		WHERE user_id = $1
		ORDER BY calendar_date DESC
		LIMIT 1
	`, userID)
	var s model.HealthTrainingLoad
	var calDate time.Time
	err := row.Scan(
		&s.UserID, &calDate, &s.ATLAcute, &s.CTLChronic, &s.AcwrPct, &s.AcwrStatus,
		&s.SourceType, &s.ExtraData, &s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health training load: %w", err)
	}
	s.CalendarDate = calDate.Format("2006-01-02")
	return &s, nil
}

// --- health_stress_snapshots ---

var stressSnapshotStatement = newHealthStatement("health_stress_snapshots", `user_id, measured_at_utc, stress_level, source_type, extra_data`)

func (db *DB) UpsertHealthStressSnapshot(ctx context.Context, s *model.HealthStressSnapshot) error {
	return writeHealth(ctx, db.Pool, stressSnapshotStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.StressLevel, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, "", &s.Origin))
}

func (db *DB) GetHealthStress(ctx context.Context, userID, from, to string) ([]model.HealthStressSnapshot, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, measured_at_utc, stress_level, source_type, extra_data, created_at
		FROM health_stress_snapshots
		WHERE user_id = $1 AND measured_at_utc BETWEEN $2::timestamptz AND $3::timestamptz
		ORDER BY measured_at_utc ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health stress: %w", err)
	}
	defer rows.Close()

	var results []model.HealthStressSnapshot
	for rows.Next() {
		var s model.HealthStressSnapshot
		if err := rows.Scan(&s.UserID, &s.MeasuredAtUTC, &s.StressLevel, &s.SourceType, &s.ExtraData, &s.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan health stress: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthStress(ctx context.Context, userID string) (*model.HealthStressSnapshot, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, measured_at_utc, stress_level, source_type, extra_data, created_at
		FROM health_stress_snapshots
		WHERE user_id = $1
		ORDER BY measured_at_utc DESC
		LIMIT 1
	`, userID)
	var s model.HealthStressSnapshot
	err := row.Scan(&s.UserID, &s.MeasuredAtUTC, &s.StressLevel, &s.SourceType, &s.ExtraData, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health stress: %w", err)
	}
	return &s, nil
}

// --- health_spo2_snapshots ---

var spO2SnapshotStatement = newHealthStatement("health_spo2_snapshots", `user_id, measured_at_utc, spo2_pct, source_type, extra_data, confidence`)

func (db *DB) UpsertHealthSpO2Snapshot(ctx context.Context, s *model.HealthSpO2Snapshot) error {
	return writeHealth(ctx, db.Pool, spO2SnapshotStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.SpO2Pct, s.SourceType, s.ExtraData, s.Confidence, healthMetadata(s.SourceType, "", &s.Origin))
}

func (db *DB) GetHealthSpO2(ctx context.Context, userID, from, to string) ([]model.HealthSpO2Snapshot, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, measured_at_utc, spo2_pct, source_type, extra_data, confidence, created_at
		FROM health_spo2_snapshots
		WHERE user_id = $1 AND measured_at_utc BETWEEN $2::timestamptz AND $3::timestamptz
		ORDER BY measured_at_utc ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health spo2: %w", err)
	}
	defer rows.Close()

	var results []model.HealthSpO2Snapshot
	for rows.Next() {
		var s model.HealthSpO2Snapshot
		if err := rows.Scan(&s.UserID, &s.MeasuredAtUTC, &s.SpO2Pct, &s.SourceType, &s.ExtraData, &s.Confidence, &s.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan health spo2: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthSpO2(ctx context.Context, userID string) (*model.HealthSpO2Snapshot, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, measured_at_utc, spo2_pct, source_type, extra_data, confidence, created_at
		FROM health_spo2_snapshots
		WHERE user_id = $1
		ORDER BY measured_at_utc DESC
		LIMIT 1
	`, userID)
	var s model.HealthSpO2Snapshot
	err := row.Scan(&s.UserID, &s.MeasuredAtUTC, &s.SpO2Pct, &s.SourceType, &s.ExtraData, &s.Confidence, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health spo2: %w", err)
	}
	return &s, nil
}

// --- health_blood_pressure ---

var bloodPressureStatement = newHealthStatement("health_blood_pressure", `user_id, measured_at_utc, systolic, diastolic, pulse, source_type, extra_data`)

func (db *DB) UpsertHealthBloodPressure(ctx context.Context, s *model.HealthBloodPressure) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return db.UpsertHealthBloodPressureTx(ctx, tx, s) })
}

func (db *DB) UpsertHealthBloodPressureTx(ctx context.Context, tx pgx.Tx, s *model.HealthBloodPressure) error {

	return writeHealth(ctx, tx, bloodPressureStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.MeasuredAtUTC, s.Systolic, s.Diastolic, s.Pulse, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, "", &s.Origin))
}

func (db *DB) GetHealthBloodPressure(ctx context.Context, userID, from, to string) ([]model.HealthBloodPressure, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, measured_at_utc, systolic, diastolic, pulse, source_type, extra_data, created_at
		FROM health_blood_pressure
		WHERE user_id = $1 AND measured_at_utc BETWEEN $2::timestamptz AND $3::timestamptz
		ORDER BY measured_at_utc ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health blood pressure: %w", err)
	}
	defer rows.Close()

	var results []model.HealthBloodPressure
	for rows.Next() {
		var s model.HealthBloodPressure
		if err := rows.Scan(
			&s.UserID, &s.MeasuredAtUTC, &s.Systolic, &s.Diastolic, &s.Pulse,
			&s.SourceType, &s.ExtraData, &s.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan health blood pressure: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthBloodPressure(ctx context.Context, userID string) (*model.HealthBloodPressure, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, measured_at_utc, systolic, diastolic, pulse, source_type, extra_data, created_at
		FROM health_blood_pressure
		WHERE user_id = $1
		ORDER BY measured_at_utc DESC
		LIMIT 1
	`, userID)
	var s model.HealthBloodPressure
	err := row.Scan(
		&s.UserID, &s.MeasuredAtUTC, &s.Systolic, &s.Diastolic, &s.Pulse,
		&s.SourceType, &s.ExtraData, &s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health blood pressure: %w", err)
	}
	return &s, nil
}

// --- health_fitness_age ---

var fitnessAgeStatement = newHealthStatement("health_fitness_age", `user_id, calendar_date, fitness_age, source_type, extra_data`)

func (db *DB) UpsertHealthFitnessAge(ctx context.Context, s *model.HealthFitnessAge) error {
	return writeHealth(ctx, db.Pool, fitnessAgeStatement.upsert, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, s.FitnessAge, s.SourceType, s.ExtraData, healthMetadata(s.SourceType, s.CalendarDate, &s.Origin))
}

func (db *DB) GetHealthFitnessAge(ctx context.Context, userID, from, to string) ([]model.HealthFitnessAge, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, calendar_date, fitness_age, source_type, extra_data, created_at
		FROM health_fitness_age
		WHERE user_id = $1 AND calendar_date BETWEEN $2::date AND $3::date
		ORDER BY calendar_date ASC
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("get health fitness age: %w", err)
	}
	defer rows.Close()

	var results []model.HealthFitnessAge
	for rows.Next() {
		var s model.HealthFitnessAge
		var calDate time.Time
		if err := rows.Scan(&s.UserID, &calDate, &s.FitnessAge, &s.SourceType, &s.ExtraData, &s.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan health fitness age: %w", err)
		}
		s.CalendarDate = calDate.Format("2006-01-02")
		results = append(results, s)
	}
	return results, rows.Err()
}

func (db *DB) GetLatestHealthFitnessAge(ctx context.Context, userID string) (*model.HealthFitnessAge, error) {
	row := db.Pool.QueryRow(ctx, `
		SELECT user_id, calendar_date, fitness_age, source_type, extra_data, created_at
		FROM health_fitness_age
		WHERE user_id = $1
		ORDER BY calendar_date DESC
		LIMIT 1
	`, userID)
	var s model.HealthFitnessAge
	var calDate time.Time
	err := row.Scan(&s.UserID, &calDate, &s.FitnessAge, &s.SourceType, &s.ExtraData, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest health fitness age: %w", err)
	}
	s.CalendarDate = calDate.Format("2006-01-02")
	return &s, nil
}

// --- GetHealthOverview ---

// GetHealthOverview returns the most recent value of every health metric for a user.
func (db *DB) GetHealthOverview(ctx context.Context, userID string) (*model.HealthOverview, error) {
	overview := &model.HealthOverview{}
	var err error

	if overview.LatestDailySummary, err = db.GetLatestHealthDailySummary(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview daily summary: %w", err)
	}
	if overview.LatestSleep, err = db.GetLatestHealthSleep(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview sleep: %w", err)
	}
	if overview.LatestHRV, err = db.GetLatestHealthHRV(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview hrv: %w", err)
	}
	if overview.LatestWeight, err = db.GetLatestHealthWeight(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview weight: %w", err)
	}
	if overview.LatestReadiness, err = db.GetLatestHealthReadiness(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview readiness: %w", err)
	}
	if overview.LatestTrainingLoad, err = db.GetLatestHealthTrainingLoad(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview training load: %w", err)
	}
	if overview.LatestStress, err = db.GetLatestHealthStress(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview stress: %w", err)
	}
	if overview.LatestSpO2, err = db.GetLatestHealthSpO2(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview spo2: %w", err)
	}
	if overview.LatestBloodPressure, err = db.GetLatestHealthBloodPressure(ctx, userID); err != nil {
		return nil, fmt.Errorf("overview blood pressure: %w", err)
	}
	if overview.LatestFitnessAge, err = db.GetLatestHealthFitnessAge(ctx, userID); err != nil {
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
	HrvMeasuredAt    *string  `json:"hrv_measured_at,omitempty"`
	RestingHR        *int     `json:"resting_hr,omitempty"`
}

// GetHealthContextForActivity returns health context (sleep, HRV, resting HR)
// from the night/morning before the given activity start time.
func (db *DB) GetHealthContextForActivity(ctx context.Context, userID, activityID string, activityStartedAt time.Time) (*HealthContext, error) {
	hc := &HealthContext{}

	activityDate, err := db.ActivityDay(ctx, userID, activityID, activityStartedAt)
	if err != nil {
		return nil, err
	}
	day, err := time.Parse(time.DateOnly, activityDate)
	if err != nil {
		return nil, err
	}
	prevDate := day.AddDate(0, 0, -1).Format(time.DateOnly)

	// Sleep: prefer the sleep record on activityDate, fall back to previous night.
	// Duration = (sleep_end_utc - sleep_start_utc) in minutes.
	row := db.Pool.QueryRow(ctx, `
		SELECT
			EXTRACT(EPOCH FROM (sleep_end_utc - sleep_start_utc))::int / 60,
			score_overall,
			deep_seconds / 60,
			rem_seconds / 60
		FROM health_sleep
		WHERE user_id = $1
		  AND calendar_date = ANY($2::date[])
		ORDER BY calendar_date DESC
		LIMIT 1
	`, userID, []string{activityDate, prevDate})
	_ = row.Scan(&hc.SleepDurationMin, &hc.SleepScore, &hc.DeepSleepMin, &hc.RemSleepMin)

	// HRV: most recent night measurement before the activity start.
	row = db.Pool.QueryRow(ctx, `
		SELECT rmssd_ms, ts::text
		FROM health_hrv_night_values
		WHERE user_id = $1
		  AND ts < $2
		ORDER BY ts DESC
		LIMIT 1
	`, userID, activityStartedAt)
	_ = row.Scan(&hc.HrvRmssd, &hc.HrvMeasuredAt)

	// Resting HR from daily summary on activity date.
	row = db.Pool.QueryRow(ctx, `
		SELECT resting_heart_rate
		FROM health_daily_summary
		WHERE user_id = $1
		  AND calendar_date = $2::date
	`, userID, activityDate)
	_ = row.Scan(&hc.RestingHR)

	if hc.SleepDurationMin == nil && hc.HrvRmssd == nil && hc.RestingHR == nil {
		return nil, nil
	}
	return hc, nil
}
