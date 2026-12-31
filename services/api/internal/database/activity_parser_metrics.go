package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// UpdateActivityParserMetrics updates all parser-derived fields on an activity
// in "metric-only" mode: sport_type, sub_type, fit_sport_id, fit_sub_sport_id,
// is_indoor, is_electric, is_virtual, and is_commute are NOT touched. This is
// the path taken when the user has manually overridden sport_type or did not
// request the sport_type recompute scope; leaving the system modifier columns
// alone means the BEFORE UPDATE trigger has no Direction-B/C/D work to do.
//
// The governed totals (distance, elevation gain/loss, moving time, average
// and maximum speed) are not written by the UPDATE: they become the file
// values of ApplyActivityTotalsTx in the same transaction under the
// activity's stream lock, so value decisions survive the reprocess and are
// re-evaluated against the refreshed file values.
func (db *DB) UpdateActivityParserMetrics(ctx context.Context, activityID string, data *model.ActivityData) error {
	var ch TotalsChange
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		ch, err = db.applyParserMetricsTx(ctx, tx, activityID, data, false)
		return err
	})
	if err != nil {
		return fmt.Errorf("update activity parser metrics: %w", err)
	}
	return db.afterParserMetrics(ctx, activityID, ch)
}

// refreshGearUsageForActivity is a private helper that looks up the activity's
// owner and calls RefreshGearUsageForActivityMetricChange. Used by both metric-
// update paths (parser-only and parser+sport+modifiers). Activities without an
// owner (deleted between the UPDATE and the lookup) are silently ignored.
func (db *DB) refreshGearUsageForActivity(ctx context.Context, activityID string) error {
	var userID string
	err := db.Pool.QueryRow(ctx, `SELECT user_id::text FROM activities WHERE id = $1`, activityID).Scan(&userID)
	if err != nil {
		// Activity vanished between the UPDATE and the lookup, or never existed:
		// nothing to refresh. Surface only unexpected errors.
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("lookup activity owner for gear-usage refresh: %w", err)
	}
	if userID == "" {
		return nil
	}
	if _, err := db.RefreshGearUsageForActivityMetricChange(ctx, activityID, userID); err != nil {
		return fmt.Errorf("refresh gear usage after activity metrics update: %w", err)
	}
	return nil
}

// UpdateActivityMetricsWithSportAndModifiers updates all parser-derived fields
// AND the sport/modifier columns (sport_type, sub_type, is_indoor, is_electric,
// is_virtual, is_commute, …). The single UPDATE statement runs inside the
// WithSystemModifierTagSyncSuspended helper so the per-row trigger does NOT
// rewrite tags / activity_tags for the row; instead the bounded
// resync at commit repairs denormalized state set-based for exactly this id.
//
// Use this on batch reprocess paths that already know the affected activity id
// (single-activity recompute included — the helper degrades to a plain tx with
// one resync call). Single-row manual edits and gear.ApplyRuleChange MUST keep
// the normal trigger path and not call this method.
//
// The governed totals go through ApplyActivityTotalsTx inside the same
// transaction, as in UpdateActivityParserMetrics.
func (db *DB) UpdateActivityMetricsWithSportAndModifiers(ctx context.Context, activityID string, data *model.ActivityData) error {
	var ch TotalsChange
	err := db.WithSystemModifierTagSyncSuspended(ctx, "metrics_sport_modifiers", []string{activityID}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ch, err = db.applyParserMetricsTx(ctx, tx, activityID, data, true)
		return err
	})
	if err != nil {
		return fmt.Errorf("update activity metrics with sport and modifiers: %w", err)
	}
	return db.afterParserMetrics(ctx, activityID, ch)
}

// buildActivityMetricsUpdateSQL constructs the parameterised UPDATE statement
// that rewrites parser-derived fields on an activity. When includeSportAndModifiers
// is false, sport_type / sub_type / fit_sport_id / fit_sub_sport_id and the four
// system modifier flags (is_indoor, is_electric, is_virtual, is_commute) are
// omitted from the SET list — see UpdateActivityParserMetrics for context.
func buildActivityMetricsUpdateSQL(activityID string, data *model.ActivityData, includeSportAndModifiers bool) (string, []any) {
	return buildParserMetricsSQL(activityID, data, parserMetricsOptions{includeSportAndModifiers: includeSportAndModifiers})
}

type parserMetricsOptions struct {
	bulk                     bool
	includeSportAndModifiers bool
	keepFusionOrigin         bool
}

func buildParserMetricsSQL(activityID string, data *model.ActivityData, opts parserMetricsOptions) (string, []any) {
	b := newSetBuilder(2) // $1 is the activity ID.
	setActivityParserMetrics(b, data, opts)
	query := fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", b.Clause())
	return query, append([]any{activityID}, b.Args()...)
}

// partClears lists the columns that a part of a recording also clears. Another
// value the part lacks is unknown, so the stored one stays.
var partClears = []string{
	"parsed_sub_type", "sub_type", "fit_sport_id", "fit_sub_sport_id",
	"ended_at", "elapsed_time_s", "timer_time_s", "start_location", "end_location",
	"source", "source_device",
}

func setActivityParserMetrics(b *setBuilder, data *model.ActivityData, opts parserMetricsOptions) {
	if data.Partial {
		b.keeps = func(column string, value any) bool {
			// A part with too little power has no normalized power.
			clears := slices.Contains(partClears, column) || column == "normalized_power_w" && data.AvgPowerValid
			return parserMetricIsNull(value) && !clears
		}
	}
	setParserSessionMetrics(b, data, opts)
	setParserMovementMetrics(b, data)
	setParserPowerAndSportMetrics(b, data)
	setParserPhysiologyMetrics(b, data)
	setParserWorkoutMetadata(b, data)
	b.SetExpr("enrichment_status = 'pending'")
}

func setParserSessionMetrics(b *setBuilder, data *model.ActivityData, opts parserMetricsOptions) {
	// Always update the parsed reference values so sport_type_is_manual
	// can be correctly determined on future PATCH requests.
	b.Set("parsed_sport_type", data.SportType)
	b.Set("parsed_sub_type", nilIfEmpty(data.SubType))

	if opts.includeSportAndModifiers {
		b.Set("sport_type", data.SportType)
		b.Set("sub_type", nilIfEmpty(data.SubType))
		b.Set("fit_sport_id", nilIfZeroI16(data.FitSportID))
		b.Set("fit_sub_sport_id", nilIfZeroI16(data.FitSubSportID))
	}

	// Time fields
	b.Set("started_at", data.StartedAt)
	b.Set("ended_at", nilIfZeroTime(data.EndedAt))
	b.Set("elapsed_time_s", nilIfZeroInt(data.ElapsedTimeS))
	b.Set("timer_time_s", data.TimerTimeS)

	// Distance, elevation gain/loss, moving time and the average/maximum
	// speed are governed totals: ApplyActivityTotalsTx writes them.

	// Elevation range
	b.Set("max_elevation_m", nilIfZeroF64(data.MaxElevationM))
	b.Set("min_elevation_m", nilIfZeroF64(data.MinElevationM))

	// Heart rate
	b.Set("avg_heart_rate", nilIfZeroF64(data.AvgHeartRate))
	b.Set("max_heart_rate", nilIfZeroInt(data.MaxHeartRate))
	b.Set("min_heart_rate", sessionIntMetric(data.MinHeartRate, data.MinHeartRateValid))

	// Power
	b.Set("avg_power_w", sessionF64Metric(data.AvgPowerW, data.AvgPowerValid))
	b.Set("max_power_w", sessionIntMetric(data.MaxPowerW, data.MaxPowerValid))
	b.Set("normalized_power_w", nilIfZeroF64(data.NormalizedPowerW))

	// Cadence / temperature
	b.Set("avg_cadence", nilIfZeroF64(data.AvgCadence))
	b.Set("avg_temperature_c", nilIfZeroF64(data.AvgTemperatureC))

	// Training load
	b.Set("tss", nilIfZeroF64(data.TSS))
	// TRIMP is owned by the load calculation. A metrics-only reparse
	// must leave the last completed load intact.
	b.Set("total_calories", sessionIntMetric(data.TotalCalories, data.TotalCaloriesValid))
	b.Set("aerobic_training_effect", sessionF64Metric(data.AerobicTrainingEffect, data.AerobicTrainingEffectValid))
	b.Set("anaerobic_training_effect", sessionF64Metric(data.AnaerobicTrainingEffect, data.AnaerobicTrainingEffectValid))
	b.Set("training_load_peak", sessionF64Metric(data.TrainingLoadPeak, data.TrainingLoadPeakValid))
	b.Set("avg_spo2_pct", sessionIntMetric(data.AvgSpo2Pct, data.AvgSpo2PctValid))
	b.Set("avg_respiration_rate", sessionF64Metric(data.AvgRespirationRate, data.AvgRespirationRateValid))
	b.Set("avg_stress_level", sessionIntMetric(data.AvgStressLevel, data.AvgStressLevelValid))
	b.Set("session_rmssd_ms", sessionIntMetric(data.SessionRmssdMs, data.SessionRmssdMsValid))
	b.Set("avg_core_temperature_c", sessionF64Metric(data.AvgCoreTemperatureC, data.AvgCoreTemperatureCValid))
	b.Set("threshold_power_w", sessionIntMetric(data.ThresholdPowerW, data.ThresholdPowerWValid))
	if opts.includeSportAndModifiers {
		// is_indoor/is_electric/is_virtual/is_commute drive the system modifier
		// tag triggers. Skip them in parser-metrics-only mode so the trigger
		// has no Direction-B/C/D work to do for this UPDATE.
		b.Set("is_indoor", data.IsIndoor)
		b.Set("is_electric", data.IsElectric)
		b.Set("is_virtual", data.IsVirtual)
		b.Set("is_commute", data.IsCommute)
	}
	b.Set("has_gps", data.HasGPS)

	setParserLocations(b, data)

	// Recorder information in a generated fusion FIT describes a donor, not
	// the origin of the merged activity.
	if !opts.keepFusionOrigin {
		b.Set("source", nilIfEmpty(data.Source))
		b.Set("source_device", nilIfEmpty(data.SourceDevice))
	}
}

// Only (0, 0) means no position. A point on either coordinate axis
// still uses the geometry expression. Missing points use a normal NULL
// assignment so the replay projection sees the same deletion as the UPDATE.
func setParserLocations(b *setBuilder, data *model.ActivityData) {
	setParserLocation(b, "start_location", data.StartLat, data.StartLng)
	setParserLocation(b, "end_location", data.EndLat, data.EndLng)
}

func setParserLocation(b *setBuilder, column string, lat, lng float64) {
	if lat == 0 && lng == 0 {
		b.Set(column, nil)
		return
	}
	i := b.NextIdx()
	b.SetExpr(fmt.Sprintf("%s = ST_SetSRID(ST_MakePoint($%d::float8, $%d::float8), 4326)", column, i+1, i), lat, lng)
	b.idx += 2
}

func setParserMovementMetrics(b *setBuilder, data *model.ActivityData) {
	// FIT SDK — Workout
	b.Set("workout_id", data.WorkoutID)

	// FIT SDK — Movement / Cycles
	b.Set("total_cycles", data.TotalCycles)
	b.Set("total_work_j", data.TotalWorkJ)
	b.Set("total_fat_calories", data.TotalFatCalories)
	b.Set("metabolic_calories", data.MetabolicCalories)
	b.Set("total_moving_time_s", data.TotalMovingTimeS)

	// FIT SDK — Swimming
	b.Set("swim_stroke", data.SwimStroke)
	b.Set("pool_length_m", data.PoolLengthM)
	b.Set("pool_length_unit", data.PoolLengthUnit)
	b.Set("num_lengths", data.NumLengths)
	b.Set("num_active_lengths", data.NumActiveLengths)
	b.Set("avg_stroke_count", data.AvgStrokeCount)
	b.Set("avg_stroke_distance_m", data.AvgStrokeDistanceM)
	b.Set("stroke_count", data.StrokeCount)
	b.Set("zone_count", data.ZoneCount)

	// FIT SDK — Cadence Extended
	b.Set("avg_fractional_cadence", data.AvgFractionalCadence)
	b.Set("max_fractional_cadence", data.MaxFractionalCadence)
	b.Set("total_fractional_cycles", data.TotalFractionalCycles)

	// FIT SDK — Running Dynamics
	b.Set("avg_vertical_oscillation_mm", data.AvgVerticalOscillationMm)
	b.Set("avg_stance_time_ms", data.AvgStanceTimeMs)
	b.Set("avg_stance_time_pct", data.AvgStanceTimePct)
	b.Set("avg_stance_time_balance_pct", data.AvgStanceTimeBalancePct)
	b.Set("avg_step_length_mm", data.AvgStepLengthMm)
	b.Set("avg_vertical_ratio_pct", data.AvgVerticalRatioPct)

	// FIT SDK — Grade
	b.Set("avg_grade_pct", data.AvgGradePct)
	b.Set("avg_pos_grade_pct", data.AvgPosGradePct)
	b.Set("avg_neg_grade_pct", data.AvgNegGradePct)
	b.Set("max_pos_grade_pct", data.MaxPosGradePct)
	b.Set("max_neg_grade_pct", data.MaxNegGradePct)

	// FIT SDK — Vertical Speed
	b.Set("avg_pos_vertical_speed_ms", data.AvgPosVerticalSpeedMs)
	b.Set("avg_neg_vertical_speed_ms", data.AvgNegVerticalSpeedMs)
	b.Set("max_pos_vertical_speed_ms", data.MaxPosVerticalSpeedMs)
	b.Set("max_neg_vertical_speed_ms", data.MaxNegVerticalSpeedMs)
	b.Set("avg_vam_ms", data.AvgVamMs)

	// FIT SDK — Altitude Extended
	b.Set("avg_altitude_m", data.AvgAltitudeM)
	b.Set("total_fractional_ascent_m", data.TotalFractionalAscentM)
	b.Set("total_fractional_descent_m", data.TotalFractionalDescentM)
}

func setParserPowerAndSportMetrics(b *setBuilder, data *model.ActivityData) {
	// FIT SDK — Pedal Analytics
	b.Set("avg_left_torque_effectiveness_pct", data.AvgLeftTorqueEffectivenessPct)
	b.Set("avg_right_torque_effectiveness_pct", data.AvgRightTorqueEffectivenessPct)
	b.Set("avg_left_pedal_smoothness_pct", data.AvgLeftPedalSmoothnessPct)
	b.Set("avg_right_pedal_smoothness_pct", data.AvgRightPedalSmoothnessPct)
	b.Set("avg_combined_pedal_smoothness_pct", data.AvgCombinedPedalSmoothnessPct)
	b.Set("avg_left_pco_mm", data.AvgLeftPcoMm)
	b.Set("avg_right_pco_mm", data.AvgRightPcoMm)
	b.Set("avg_left_power_phase_start_deg", data.AvgLeftPowerPhaseStartDeg)
	b.Set("avg_left_power_phase_end_deg", data.AvgLeftPowerPhaseEndDeg)
	b.Set("avg_left_power_phase_peak_start_deg", data.AvgLeftPowerPhasePeakStartDeg)
	b.Set("avg_left_power_phase_peak_end_deg", data.AvgLeftPowerPhasePeakEndDeg)
	b.Set("avg_right_power_phase_start_deg", data.AvgRightPowerPhaseStartDeg)
	b.Set("avg_right_power_phase_end_deg", data.AvgRightPowerPhaseEndDeg)
	b.Set("avg_right_power_phase_peak_start_deg", data.AvgRightPowerPhasePeakStartDeg)
	b.Set("avg_right_power_phase_peak_end_deg", data.AvgRightPowerPhasePeakEndDeg)

	// FIT SDK — Power/Cadence by Position
	b.Set("avg_power_position_w", data.AvgPowerPositionW)
	b.Set("max_power_position_w", data.MaxPowerPositionW)
	b.Set("avg_cadence_position", data.AvgCadencePosition)
	b.Set("max_cadence_position", data.MaxCadencePosition)

	// FIT SDK — Standing/Sitting
	b.Set("time_standing_s", data.TimeStandingS)
	b.Set("stand_count", data.StandCount)

	// FIT SDK — E-Bike
	b.Set("avg_lev_motor_power_w", data.AvgLevMotorPowerW)
	b.Set("max_lev_motor_power_w", data.MaxLevMotorPowerW)
	b.Set("lev_battery_consumption_pct", data.LevBatteryConsumptionPct)

	// FIT SDK — MTB Grit/Flow
	b.Set("total_grit", data.TotalGrit)
	b.Set("total_flow", data.TotalFlow)
	b.Set("avg_grit", data.AvgGrit)
	b.Set("avg_flow", data.AvgFlow)

	// FIT SDK — Jumps
	b.Set("jump_count", data.JumpCount)

	// FIT SDK — Ball Sports
	b.Set("max_ball_speed_ms", data.MaxBallSpeedMs)
	b.Set("avg_ball_speed_ms", data.AvgBallSpeedMs)
	b.Set("player_score", data.PlayerScore)
	b.Set("opponent_score", data.OpponentScore)
	b.Set("opponent_name", data.OpponentName)
}

func setParserPhysiologyMetrics(b *setBuilder, data *model.ActivityData) {
	// FIT SDK — Hemoglobin
	b.Set("avg_total_hemoglobin_conc", data.AvgTotalHemoglobinConc)
	b.Set("min_total_hemoglobin_conc", data.MinTotalHemoglobinConc)
	b.Set("max_total_hemoglobin_conc", data.MaxTotalHemoglobinConc)
	b.Set("avg_saturated_hemoglobin_pct", data.AvgSaturatedHemoglobinPct)
	b.Set("min_saturated_hemoglobin_pct", data.MinSaturatedHemoglobinPct)
	b.Set("max_saturated_hemoglobin_pct", data.MaxSaturatedHemoglobinPct)

	// FIT SDK — Diving
	b.Set("avg_depth_m", data.AvgDepthM)
	b.Set("max_depth_m", data.MaxDepthM)
	b.Set("surface_interval_s", data.SurfaceIntervalS)
	b.Set("dive_number", data.DiveNumber)
	b.Set("start_cns_pct", data.StartCnsPct)
	b.Set("end_cns_pct", data.EndCnsPct)
	b.Set("start_n2_pct", data.StartN2Pct)
	b.Set("end_n2_pct", data.EndN2Pct)
	b.Set("o2_toxicity_otu", data.O2ToxicityOtu)

	// FIT SDK — Respiration / HRV Extended
	b.Set("max_respiration_rate", data.MaxRespirationRate)
	b.Set("min_respiration_rate", data.MinRespirationRate)
	b.Set("sdrr_hrv_ms", data.SdrrHrvMs)

	// FIT SDK — Temperature Extended
	b.Set("min_core_temperature_c", data.MinCoreTemperatureC)
	b.Set("max_core_temperature_c", data.MaxCoreTemperatureC)

	// FIT SDK — Misc
	b.Set("avg_lap_time_s", data.AvgLapTimeS)
	b.Set("best_lap_index", data.BestLapIndex)
	b.Set("num_laps", data.NumLaps)
	b.Set("first_lap_index", data.FirstLapIndex)
	b.Set("intensity_factor", data.IntensityFactor)
	b.Set("left_right_balance", data.LeftRightBalance)
	b.Set("sport_profile_name", data.SportProfileName)
	b.Set("sport_index", data.SportIndex)
	b.Set("nec_lat", data.NecLat)
	b.Set("nec_lng", data.NecLng)
	b.Set("swc_lat", data.SwcLat)
	b.Set("swc_lng", data.SwcLng)
}

func setParserWorkoutMetadata(b *setBuilder, data *model.ActivityData) {
	// Manual entry / Workout feel & RPE. The user can enter feel and effort,
	// so the file only adds missing ones.
	b.Set("is_manual_entry", data.IsManualEntry)
	b.SetIfNull("workout_feel", sessionIntMetric(data.WorkoutFeel, data.WorkoutFeelValid))
	b.SetIfNull("workout_rpe", nilIfZeroInt(data.WorkoutRpe))

	// FIT SDK — GPS quality
	b.Set("gps_accuracy_m", nilIfZeroInt(data.GpsAccuracyM))

	// FIT SDK — New session fields (recompute support)
	b.Set("max_cadence", nilIfZeroInt(data.MaxCadence))
	b.Set("min_temperature_c", data.MinTemperatureC)
	b.Set("max_temperature_c", data.MaxTemperatureC)
	b.Set("num_sessions", nilIfZeroInt(data.NumSessions))
	b.Set("vo2max_ml_kg_min", data.Vo2MaxMlKgMin)
	b.Set("vo2max_calibrated", data.Vo2MaxCalibrated)
	b.Set("vo2max_hr_source", data.Vo2MaxHrSource)
	b.Set("vo2max_speed_source", data.Vo2MaxSpeedSource)

	// Suunto — Training Load Metrics
	b.Set("suunto_vo2max", data.SuuntoVO2max)
	b.Set("suunto_peak_epoc", data.SuuntoPeakEPOC)
	b.Set("suunto_recovery_time_h", data.SuuntoRecoveryTimeH)
}
