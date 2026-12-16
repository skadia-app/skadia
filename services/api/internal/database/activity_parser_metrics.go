package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
// rewrite tags / activity_tags / activity_count for the row; instead the bounded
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
	args := []any{activityID} // $1
	argIdx := 2

	idx := func() string {
		s := fmt.Sprintf("$%d", argIdx)
		argIdx++
		return s
	}

	var sets []string

	// Always update the parsed reference values so sport_type_is_manual
	// can be correctly determined on future PATCH requests.
	sets = append(sets, fmt.Sprintf("parsed_sport_type = %s", idx()))
	args = append(args, data.SportType)
	sets = append(sets, fmt.Sprintf("parsed_sub_type = %s", idx()))
	args = append(args, nilIfEmpty(data.SubType))

	if includeSportAndModifiers {
		sets = append(sets, fmt.Sprintf("sport_type = %s", idx()))
		args = append(args, data.SportType)
		sets = append(sets, fmt.Sprintf("sub_type = %s", idx()))
		args = append(args, nilIfEmpty(data.SubType))
		sets = append(sets, fmt.Sprintf("fit_sport_id = %s", idx()))
		args = append(args, nilIfZeroI16(data.FitSportID))
		sets = append(sets, fmt.Sprintf("fit_sub_sport_id = %s", idx()))
		args = append(args, nilIfZeroI16(data.FitSubSportID))
	}

	// Time fields
	sets = append(sets, fmt.Sprintf("started_at = %s", idx()))
	args = append(args, data.StartedAt)
	sets = append(sets, fmt.Sprintf("ended_at = %s", idx()))
	args = append(args, nilIfZeroTime(data.EndedAt))
	sets = append(sets, fmt.Sprintf("elapsed_time_s = %s", idx()))
	args = append(args, nilIfZeroInt(data.ElapsedTimeS))

	// Distance, elevation gain/loss, moving time and the average/maximum
	// speed are governed totals: ApplyActivityTotalsTx writes them.

	// Elevation range
	sets = append(sets, fmt.Sprintf("max_elevation_m = %s", idx()))
	args = append(args, nilIfZeroF64(data.MaxElevationM))
	sets = append(sets, fmt.Sprintf("min_elevation_m = %s", idx()))
	args = append(args, nilIfZeroF64(data.MinElevationM))

	// Heart rate
	sets = append(sets, fmt.Sprintf("avg_heart_rate = %s", idx()))
	args = append(args, nilIfZeroF64(data.AvgHeartRate))
	sets = append(sets, fmt.Sprintf("max_heart_rate = %s", idx()))
	args = append(args, nilIfZeroInt(data.MaxHeartRate))
	sets = append(sets, fmt.Sprintf("min_heart_rate = %s", idx()))
	args = append(args, sessionIntMetric(data.MinHeartRate, data.MinHeartRateValid))

	// Power
	sets = append(sets, fmt.Sprintf("avg_power_w = %s", idx()))
	args = append(args, nilIfZeroF64(data.AvgPowerW))
	sets = append(sets, fmt.Sprintf("max_power_w = %s", idx()))
	args = append(args, nilIfZeroInt(data.MaxPowerW))
	sets = append(sets, fmt.Sprintf("normalized_power_w = %s", idx()))
	args = append(args, nilIfZeroF64(data.NormalizedPowerW))

	// Cadence / temperature
	sets = append(sets, fmt.Sprintf("avg_cadence = %s", idx()))
	args = append(args, nilIfZeroF64(data.AvgCadence))
	sets = append(sets, fmt.Sprintf("avg_temperature_c = %s", idx()))
	args = append(args, nilIfZeroF64(data.AvgTemperatureC))

	// Training load
	sets = append(sets, fmt.Sprintf("tss = %s", idx()))
	args = append(args, nilIfZeroF64(data.TSS))
	// TRIMP is owned by the load calculation. A metrics-only reparse
	// must leave the last completed load intact.
	sets = append(sets, fmt.Sprintf("total_calories = %s", idx()))
	args = append(args, sessionIntMetric(data.TotalCalories, data.TotalCaloriesValid))
	sets = append(sets, fmt.Sprintf("aerobic_training_effect = %s", idx()))
	args = append(args, sessionF64Metric(data.AerobicTrainingEffect, data.AerobicTrainingEffectValid))
	sets = append(sets, fmt.Sprintf("anaerobic_training_effect = %s", idx()))
	args = append(args, sessionF64Metric(data.AnaerobicTrainingEffect, data.AnaerobicTrainingEffectValid))
	sets = append(sets, fmt.Sprintf("training_load_peak = %s", idx()))
	args = append(args, sessionF64Metric(data.TrainingLoadPeak, data.TrainingLoadPeakValid))
	sets = append(sets, fmt.Sprintf("avg_spo2_pct = %s", idx()))
	args = append(args, sessionIntMetric(data.AvgSpo2Pct, data.AvgSpo2PctValid))
	sets = append(sets, fmt.Sprintf("avg_respiration_rate = %s", idx()))
	args = append(args, sessionF64Metric(data.AvgRespirationRate, data.AvgRespirationRateValid))
	sets = append(sets, fmt.Sprintf("avg_stress_level = %s", idx()))
	args = append(args, sessionIntMetric(data.AvgStressLevel, data.AvgStressLevelValid))
	sets = append(sets, fmt.Sprintf("session_rmssd_ms = %s", idx()))
	args = append(args, sessionIntMetric(data.SessionRmssdMs, data.SessionRmssdMsValid))
	sets = append(sets, fmt.Sprintf("avg_core_temperature_c = %s", idx()))
	args = append(args, sessionF64Metric(data.AvgCoreTemperatureC, data.AvgCoreTemperatureCValid))
	sets = append(sets, fmt.Sprintf("threshold_power_w = %s", idx()))
	args = append(args, sessionIntMetric(data.ThresholdPowerW, data.ThresholdPowerWValid))
	if includeSportAndModifiers {
		// is_indoor/is_electric/is_virtual/is_commute drive the system modifier
		// tag triggers. Skip them in parser-metrics-only mode so the trigger
		// has no Direction-B/C/D work to do for this UPDATE.
		sets = append(sets, fmt.Sprintf("is_indoor = %s", idx()))
		args = append(args, data.IsIndoor)
		sets = append(sets, fmt.Sprintf("is_electric = %s", idx()))
		args = append(args, data.IsElectric)
		sets = append(sets, fmt.Sprintf("is_virtual = %s", idx()))
		args = append(args, data.IsVirtual)
		sets = append(sets, fmt.Sprintf("is_commute = %s", idx()))
		args = append(args, data.IsCommute)
	}
	sets = append(sets, fmt.Sprintf("has_gps = %s", idx()))
	args = append(args, data.HasGPS)

	// Location (start)
	latIdx := idx()
	lngIdx := idx()
	sets = append(sets, fmt.Sprintf(
		"start_location = CASE WHEN %s::float8 != 0 THEN ST_SetSRID(ST_MakePoint(%s::float8, %s::float8), 4326) ELSE NULL END",
		latIdx, lngIdx, latIdx))
	args = append(args, data.StartLat, data.StartLng)

	// Location (end)
	latIdx = idx()
	lngIdx = idx()
	sets = append(sets, fmt.Sprintf(
		"end_location = CASE WHEN %s::float8 != 0 THEN ST_SetSRID(ST_MakePoint(%s::float8, %s::float8), 4326) ELSE NULL END",
		latIdx, lngIdx, latIdx))
	args = append(args, data.EndLat, data.EndLng)

	// Source
	sets = append(sets, fmt.Sprintf("source = %s", idx()))
	args = append(args, nilIfEmpty(data.Source))
	sets = append(sets, fmt.Sprintf("source_device = %s", idx()))
	args = append(args, nilIfEmpty(data.SourceDevice))

	// FIT SDK — Workout
	sets = append(sets, fmt.Sprintf("workout_id = %s", idx()))
	args = append(args, data.WorkoutID)

	// FIT SDK — Movement / Cycles
	sets = append(sets, fmt.Sprintf("total_cycles = %s", idx()))
	args = append(args, data.TotalCycles)
	sets = append(sets, fmt.Sprintf("total_work_j = %s", idx()))
	args = append(args, data.TotalWorkJ)
	sets = append(sets, fmt.Sprintf("total_fat_calories = %s", idx()))
	args = append(args, data.TotalFatCalories)
	sets = append(sets, fmt.Sprintf("metabolic_calories = %s", idx()))
	args = append(args, data.MetabolicCalories)
	sets = append(sets, fmt.Sprintf("total_moving_time_s = %s", idx()))
	args = append(args, data.TotalMovingTimeS)

	// FIT SDK — Swimming
	sets = append(sets, fmt.Sprintf("swim_stroke = %s", idx()))
	args = append(args, data.SwimStroke)
	sets = append(sets, fmt.Sprintf("pool_length_m = %s", idx()))
	args = append(args, data.PoolLengthM)
	sets = append(sets, fmt.Sprintf("pool_length_unit = %s", idx()))
	args = append(args, data.PoolLengthUnit)
	sets = append(sets, fmt.Sprintf("num_lengths = %s", idx()))
	args = append(args, data.NumLengths)
	sets = append(sets, fmt.Sprintf("num_active_lengths = %s", idx()))
	args = append(args, data.NumActiveLengths)
	sets = append(sets, fmt.Sprintf("avg_stroke_count = %s", idx()))
	args = append(args, data.AvgStrokeCount)
	sets = append(sets, fmt.Sprintf("avg_stroke_distance_m = %s", idx()))
	args = append(args, data.AvgStrokeDistanceM)
	sets = append(sets, fmt.Sprintf("stroke_count = %s", idx()))
	args = append(args, data.StrokeCount)
	sets = append(sets, fmt.Sprintf("zone_count = %s", idx()))
	args = append(args, data.ZoneCount)

	// FIT SDK — Cadence Extended
	sets = append(sets, fmt.Sprintf("avg_fractional_cadence = %s", idx()))
	args = append(args, data.AvgFractionalCadence)
	sets = append(sets, fmt.Sprintf("max_fractional_cadence = %s", idx()))
	args = append(args, data.MaxFractionalCadence)
	sets = append(sets, fmt.Sprintf("total_fractional_cycles = %s", idx()))
	args = append(args, data.TotalFractionalCycles)

	// FIT SDK — Running Dynamics
	sets = append(sets, fmt.Sprintf("avg_vertical_oscillation_mm = %s", idx()))
	args = append(args, data.AvgVerticalOscillationMm)
	sets = append(sets, fmt.Sprintf("avg_stance_time_ms = %s", idx()))
	args = append(args, data.AvgStanceTimeMs)
	sets = append(sets, fmt.Sprintf("avg_stance_time_pct = %s", idx()))
	args = append(args, data.AvgStanceTimePct)
	sets = append(sets, fmt.Sprintf("avg_stance_time_balance_pct = %s", idx()))
	args = append(args, data.AvgStanceTimeBalancePct)
	sets = append(sets, fmt.Sprintf("avg_step_length_mm = %s", idx()))
	args = append(args, data.AvgStepLengthMm)
	sets = append(sets, fmt.Sprintf("avg_vertical_ratio_pct = %s", idx()))
	args = append(args, data.AvgVerticalRatioPct)

	// FIT SDK — Grade
	sets = append(sets, fmt.Sprintf("avg_grade_pct = %s", idx()))
	args = append(args, data.AvgGradePct)
	sets = append(sets, fmt.Sprintf("avg_pos_grade_pct = %s", idx()))
	args = append(args, data.AvgPosGradePct)
	sets = append(sets, fmt.Sprintf("avg_neg_grade_pct = %s", idx()))
	args = append(args, data.AvgNegGradePct)
	sets = append(sets, fmt.Sprintf("max_pos_grade_pct = %s", idx()))
	args = append(args, data.MaxPosGradePct)
	sets = append(sets, fmt.Sprintf("max_neg_grade_pct = %s", idx()))
	args = append(args, data.MaxNegGradePct)

	// FIT SDK — Vertical Speed
	sets = append(sets, fmt.Sprintf("avg_pos_vertical_speed_ms = %s", idx()))
	args = append(args, data.AvgPosVerticalSpeedMs)
	sets = append(sets, fmt.Sprintf("avg_neg_vertical_speed_ms = %s", idx()))
	args = append(args, data.AvgNegVerticalSpeedMs)
	sets = append(sets, fmt.Sprintf("max_pos_vertical_speed_ms = %s", idx()))
	args = append(args, data.MaxPosVerticalSpeedMs)
	sets = append(sets, fmt.Sprintf("max_neg_vertical_speed_ms = %s", idx()))
	args = append(args, data.MaxNegVerticalSpeedMs)
	sets = append(sets, fmt.Sprintf("avg_vam_ms = %s", idx()))
	args = append(args, data.AvgVamMs)

	// FIT SDK — Altitude Extended
	sets = append(sets, fmt.Sprintf("avg_altitude_m = %s", idx()))
	args = append(args, data.AvgAltitudeM)
	sets = append(sets, fmt.Sprintf("total_fractional_ascent_m = %s", idx()))
	args = append(args, data.TotalFractionalAscentM)
	sets = append(sets, fmt.Sprintf("total_fractional_descent_m = %s", idx()))
	args = append(args, data.TotalFractionalDescentM)

	// FIT SDK — Pedal Analytics
	sets = append(sets, fmt.Sprintf("avg_left_torque_effectiveness_pct = %s", idx()))
	args = append(args, data.AvgLeftTorqueEffectivenessPct)
	sets = append(sets, fmt.Sprintf("avg_right_torque_effectiveness_pct = %s", idx()))
	args = append(args, data.AvgRightTorqueEffectivenessPct)
	sets = append(sets, fmt.Sprintf("avg_left_pedal_smoothness_pct = %s", idx()))
	args = append(args, data.AvgLeftPedalSmoothnessPct)
	sets = append(sets, fmt.Sprintf("avg_right_pedal_smoothness_pct = %s", idx()))
	args = append(args, data.AvgRightPedalSmoothnessPct)
	sets = append(sets, fmt.Sprintf("avg_combined_pedal_smoothness_pct = %s", idx()))
	args = append(args, data.AvgCombinedPedalSmoothnessPct)
	sets = append(sets, fmt.Sprintf("avg_left_pco_mm = %s", idx()))
	args = append(args, data.AvgLeftPcoMm)
	sets = append(sets, fmt.Sprintf("avg_right_pco_mm = %s", idx()))
	args = append(args, data.AvgRightPcoMm)
	sets = append(sets, fmt.Sprintf("avg_left_power_phase_start_deg = %s", idx()))
	args = append(args, data.AvgLeftPowerPhaseStartDeg)
	sets = append(sets, fmt.Sprintf("avg_left_power_phase_end_deg = %s", idx()))
	args = append(args, data.AvgLeftPowerPhaseEndDeg)
	sets = append(sets, fmt.Sprintf("avg_left_power_phase_peak_start_deg = %s", idx()))
	args = append(args, data.AvgLeftPowerPhasePeakStartDeg)
	sets = append(sets, fmt.Sprintf("avg_left_power_phase_peak_end_deg = %s", idx()))
	args = append(args, data.AvgLeftPowerPhasePeakEndDeg)
	sets = append(sets, fmt.Sprintf("avg_right_power_phase_start_deg = %s", idx()))
	args = append(args, data.AvgRightPowerPhaseStartDeg)
	sets = append(sets, fmt.Sprintf("avg_right_power_phase_end_deg = %s", idx()))
	args = append(args, data.AvgRightPowerPhaseEndDeg)
	sets = append(sets, fmt.Sprintf("avg_right_power_phase_peak_start_deg = %s", idx()))
	args = append(args, data.AvgRightPowerPhasePeakStartDeg)
	sets = append(sets, fmt.Sprintf("avg_right_power_phase_peak_end_deg = %s", idx()))
	args = append(args, data.AvgRightPowerPhasePeakEndDeg)

	// FIT SDK — Power/Cadence by Position
	sets = append(sets, fmt.Sprintf("avg_power_position_w = %s", idx()))
	args = append(args, data.AvgPowerPositionW)
	sets = append(sets, fmt.Sprintf("max_power_position_w = %s", idx()))
	args = append(args, data.MaxPowerPositionW)
	sets = append(sets, fmt.Sprintf("avg_cadence_position = %s", idx()))
	args = append(args, data.AvgCadencePosition)
	sets = append(sets, fmt.Sprintf("max_cadence_position = %s", idx()))
	args = append(args, data.MaxCadencePosition)

	// FIT SDK — Standing/Sitting
	sets = append(sets, fmt.Sprintf("time_standing_s = %s", idx()))
	args = append(args, data.TimeStandingS)
	sets = append(sets, fmt.Sprintf("stand_count = %s", idx()))
	args = append(args, data.StandCount)

	// FIT SDK — E-Bike
	sets = append(sets, fmt.Sprintf("avg_lev_motor_power_w = %s", idx()))
	args = append(args, data.AvgLevMotorPowerW)
	sets = append(sets, fmt.Sprintf("max_lev_motor_power_w = %s", idx()))
	args = append(args, data.MaxLevMotorPowerW)
	sets = append(sets, fmt.Sprintf("lev_battery_consumption_pct = %s", idx()))
	args = append(args, data.LevBatteryConsumptionPct)

	// FIT SDK — MTB Grit/Flow
	sets = append(sets, fmt.Sprintf("total_grit = %s", idx()))
	args = append(args, data.TotalGrit)
	sets = append(sets, fmt.Sprintf("total_flow = %s", idx()))
	args = append(args, data.TotalFlow)
	sets = append(sets, fmt.Sprintf("avg_grit = %s", idx()))
	args = append(args, data.AvgGrit)
	sets = append(sets, fmt.Sprintf("avg_flow = %s", idx()))
	args = append(args, data.AvgFlow)

	// FIT SDK — Jumps
	sets = append(sets, fmt.Sprintf("jump_count = %s", idx()))
	args = append(args, data.JumpCount)

	// FIT SDK — Ball Sports
	sets = append(sets, fmt.Sprintf("max_ball_speed_ms = %s", idx()))
	args = append(args, data.MaxBallSpeedMs)
	sets = append(sets, fmt.Sprintf("avg_ball_speed_ms = %s", idx()))
	args = append(args, data.AvgBallSpeedMs)
	sets = append(sets, fmt.Sprintf("player_score = %s", idx()))
	args = append(args, data.PlayerScore)
	sets = append(sets, fmt.Sprintf("opponent_score = %s", idx()))
	args = append(args, data.OpponentScore)
	sets = append(sets, fmt.Sprintf("opponent_name = %s", idx()))
	args = append(args, data.OpponentName)

	// FIT SDK — Hemoglobin
	sets = append(sets, fmt.Sprintf("avg_total_hemoglobin_conc = %s", idx()))
	args = append(args, data.AvgTotalHemoglobinConc)
	sets = append(sets, fmt.Sprintf("min_total_hemoglobin_conc = %s", idx()))
	args = append(args, data.MinTotalHemoglobinConc)
	sets = append(sets, fmt.Sprintf("max_total_hemoglobin_conc = %s", idx()))
	args = append(args, data.MaxTotalHemoglobinConc)
	sets = append(sets, fmt.Sprintf("avg_saturated_hemoglobin_pct = %s", idx()))
	args = append(args, data.AvgSaturatedHemoglobinPct)
	sets = append(sets, fmt.Sprintf("min_saturated_hemoglobin_pct = %s", idx()))
	args = append(args, data.MinSaturatedHemoglobinPct)
	sets = append(sets, fmt.Sprintf("max_saturated_hemoglobin_pct = %s", idx()))
	args = append(args, data.MaxSaturatedHemoglobinPct)

	// FIT SDK — Diving
	sets = append(sets, fmt.Sprintf("avg_depth_m = %s", idx()))
	args = append(args, data.AvgDepthM)
	sets = append(sets, fmt.Sprintf("max_depth_m = %s", idx()))
	args = append(args, data.MaxDepthM)
	sets = append(sets, fmt.Sprintf("surface_interval_s = %s", idx()))
	args = append(args, data.SurfaceIntervalS)
	sets = append(sets, fmt.Sprintf("dive_number = %s", idx()))
	args = append(args, data.DiveNumber)
	sets = append(sets, fmt.Sprintf("start_cns_pct = %s", idx()))
	args = append(args, data.StartCnsPct)
	sets = append(sets, fmt.Sprintf("end_cns_pct = %s", idx()))
	args = append(args, data.EndCnsPct)
	sets = append(sets, fmt.Sprintf("start_n2_pct = %s", idx()))
	args = append(args, data.StartN2Pct)
	sets = append(sets, fmt.Sprintf("end_n2_pct = %s", idx()))
	args = append(args, data.EndN2Pct)
	sets = append(sets, fmt.Sprintf("o2_toxicity_otu = %s", idx()))
	args = append(args, data.O2ToxicityOtu)

	// FIT SDK — Respiration / HRV Extended
	sets = append(sets, fmt.Sprintf("max_respiration_rate = %s", idx()))
	args = append(args, data.MaxRespirationRate)
	sets = append(sets, fmt.Sprintf("min_respiration_rate = %s", idx()))
	args = append(args, data.MinRespirationRate)
	sets = append(sets, fmt.Sprintf("sdrr_hrv_ms = %s", idx()))
	args = append(args, data.SdrrHrvMs)

	// FIT SDK — Temperature Extended
	sets = append(sets, fmt.Sprintf("min_core_temperature_c = %s", idx()))
	args = append(args, data.MinCoreTemperatureC)
	sets = append(sets, fmt.Sprintf("max_core_temperature_c = %s", idx()))
	args = append(args, data.MaxCoreTemperatureC)

	// FIT SDK — Misc
	sets = append(sets, fmt.Sprintf("avg_lap_time_s = %s", idx()))
	args = append(args, data.AvgLapTimeS)
	sets = append(sets, fmt.Sprintf("best_lap_index = %s", idx()))
	args = append(args, data.BestLapIndex)
	sets = append(sets, fmt.Sprintf("num_laps = %s", idx()))
	args = append(args, data.NumLaps)
	sets = append(sets, fmt.Sprintf("first_lap_index = %s", idx()))
	args = append(args, data.FirstLapIndex)
	sets = append(sets, fmt.Sprintf("intensity_factor = %s", idx()))
	args = append(args, data.IntensityFactor)
	sets = append(sets, fmt.Sprintf("left_right_balance = %s", idx()))
	args = append(args, data.LeftRightBalance)
	sets = append(sets, fmt.Sprintf("sport_profile_name = %s", idx()))
	args = append(args, data.SportProfileName)
	sets = append(sets, fmt.Sprintf("sport_index = %s", idx()))
	args = append(args, data.SportIndex)
	sets = append(sets, fmt.Sprintf("nec_lat = %s", idx()))
	args = append(args, data.NecLat)
	sets = append(sets, fmt.Sprintf("nec_lng = %s", idx()))
	args = append(args, data.NecLng)
	sets = append(sets, fmt.Sprintf("swc_lat = %s", idx()))
	args = append(args, data.SwcLat)
	sets = append(sets, fmt.Sprintf("swc_lng = %s", idx()))
	args = append(args, data.SwcLng)

	// Manual entry / Workout feel & RPE
	sets = append(sets, fmt.Sprintf("is_manual_entry = %s", idx()))
	args = append(args, data.IsManualEntry)
	sets = append(sets, fmt.Sprintf("workout_feel = %s", idx()))
	args = append(args, nilIfZeroInt(data.WorkoutFeel))
	sets = append(sets, fmt.Sprintf("workout_rpe = %s", idx()))
	args = append(args, nilIfZeroInt(data.WorkoutRpe))

	// FIT SDK — GPS quality
	sets = append(sets, fmt.Sprintf("gps_accuracy_m = %s", idx()))
	args = append(args, nilIfZeroInt(data.GpsAccuracyM))

	// FIT SDK — New session fields (recompute support)
	sets = append(sets, fmt.Sprintf("max_cadence = %s", idx()))
	args = append(args, nilIfZeroInt(data.MaxCadence))
	sets = append(sets, fmt.Sprintf("min_temperature_c = %s", idx()))
	args = append(args, data.MinTemperatureC)
	sets = append(sets, fmt.Sprintf("max_temperature_c = %s", idx()))
	args = append(args, data.MaxTemperatureC)
	sets = append(sets, fmt.Sprintf("num_sessions = %s", idx()))
	args = append(args, nilIfZeroInt(data.NumSessions))
	sets = append(sets, fmt.Sprintf("vo2max_ml_kg_min = %s", idx()))
	args = append(args, data.Vo2MaxMlKgMin)
	sets = append(sets, fmt.Sprintf("vo2max_calibrated = %s", idx()))
	args = append(args, data.Vo2MaxCalibrated)
	sets = append(sets, fmt.Sprintf("vo2max_hr_source = %s", idx()))
	args = append(args, data.Vo2MaxHrSource)
	sets = append(sets, fmt.Sprintf("vo2max_speed_source = %s", idx()))
	args = append(args, data.Vo2MaxSpeedSource)

	// Suunto — Training Load Metrics
	sets = append(sets, fmt.Sprintf("suunto_vo2max = %s", idx()))
	args = append(args, data.SuuntoVO2max)
	sets = append(sets, fmt.Sprintf("suunto_peak_epoc = %s", idx()))
	args = append(args, data.SuuntoPeakEPOC)
	sets = append(sets, fmt.Sprintf("suunto_recovery_time_h = %s", idx()))
	args = append(args, data.SuuntoRecoveryTimeH)

	// Always reset enrichment and timestamp
	sets = append(sets, "enrichment_status = 'pending'")

	query := fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", strings.Join(sets, ", "))
	return query, args
}
