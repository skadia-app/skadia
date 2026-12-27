package database

import (
	"github.com/jackc/pgx/v5/pgtype/zeronull"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// lapColumnsSQL is the column list of a lap without its activity, in the order
// of lapInsertValues and lapScanDest.
const lapColumnsSQL = `
	id, message_index, start_time, end_time,
	lap_trigger, sport, sub_sport,
	total_elapsed_time_s, total_timer_time_s, total_moving_time_s,
	total_distance_m, total_ascent_m, total_descent_m, total_calories,
	avg_speed_ms, max_speed_ms,
	avg_heart_rate, max_heart_rate, min_heart_rate,
	avg_cadence, max_cadence,
	avg_power_w, max_power_w, normalized_power_w,
	avg_temperature_c,
	start_lat, start_lng, end_lat, end_lng,
	total_work_j, intensity, swim_stroke,
	num_lengths, num_active_lengths,
	avg_altitude_m, max_altitude_m, min_altitude_m,
	total_cycles, total_fat_calories, avg_stroke_distance_m,
	first_length_index, avg_fractional_cadence, max_fractional_cadence,
	total_fractional_cycles, stroke_count, zone_count,
	avg_vertical_oscillation_mm, avg_stance_time_ms, avg_stance_time_pct,
	avg_stance_time_balance_pct, avg_step_length_mm, avg_vertical_ratio_pct,
	avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct,
	max_pos_grade_pct, max_neg_grade_pct,
	avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
	max_pos_vertical_speed_ms, max_neg_vertical_speed_ms, avg_vam_ms,
	max_temperature_c, min_temperature_c,
	avg_core_temperature_c, min_core_temperature_c, max_core_temperature_c,
	avg_left_torque_effectiveness_pct, avg_right_torque_effectiveness_pct,
	avg_left_pedal_smoothness_pct, avg_right_pedal_smoothness_pct,
	avg_combined_pedal_smoothness_pct,
	avg_left_pco_mm, avg_right_pco_mm,
	avg_left_power_phase_start_deg, avg_left_power_phase_end_deg,
	avg_left_power_phase_peak_start_deg, avg_left_power_phase_peak_end_deg,
	avg_right_power_phase_start_deg, avg_right_power_phase_end_deg,
	avg_right_power_phase_peak_start_deg, avg_right_power_phase_peak_end_deg,
	avg_power_position_w, max_power_position_w,
	avg_cadence_position, max_cadence_position,
	time_standing_s, stand_count,
	left_right_balance,
	avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
	total_grit, total_flow, avg_grit, avg_flow,
	jump_count,
	player_score, opponent_score,
	avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
	avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
	avg_depth_m, max_depth_m,
	avg_respiration_rate, max_respiration_rate,
	total_fractional_ascent_m, total_fractional_descent_m,
	repetition_num, wkt_step_index, event_group, gps_accuracy_m`

// lapInsertValues returns the values of lapColumnsSQL for one recorded lap.
// Zero values of the plain fields are stored as NULL, a timer only when the
// recording has none.
func lapInsertValues(l *model.LapRecord) []any {
	timer := nilIfZeroF64(l.TotalTimerTimeS)
	if l.HasTimer {
		timer = &l.TotalTimerTimeS
	}
	return []any{
		l.ID, l.MessageIndex, nilIfZeroTime(l.StartTime), nilIfZeroTime(l.EndTime),
		nilIfEmpty(l.LapTrigger), nilIfEmpty(l.Sport), nilIfEmpty(l.SubSport),
		nilIfZeroF64(l.TotalElapsedTimeS), timer, nilIfZeroF64(l.TotalMovingTimeS),
		nilIfZeroF64(l.TotalDistanceM), nilIfZeroInt(l.TotalAscentM), nilIfZeroInt(l.TotalDescentM), nilIfZeroInt(l.TotalCalories),
		nilIfZeroF64(l.AvgSpeedMS), nilIfZeroF64(l.MaxSpeedMS),
		nilIfZeroInt(l.AvgHeartRate), nilIfZeroInt(l.MaxHeartRate), nilIfZeroInt(l.MinHeartRate),
		nilIfZeroInt(l.AvgCadence), nilIfZeroInt(l.MaxCadence),
		nilIfZeroInt(l.AvgPowerW), nilIfZeroInt(l.MaxPowerW), nilIfZeroInt(l.NormalizedPowerW),
		nilIfZeroInt(l.AvgTemperatureC),
		nilIfZeroF64(l.StartLat), nilIfZeroF64(l.StartLng), nilIfZeroF64(l.EndLat), nilIfZeroF64(l.EndLng),
		recordingCount(l.TotalWorkJ), nilIfEmpty(l.Intensity), nilIfEmpty(l.SwimStroke),
		nilIfZeroInt(l.NumLengths), nilIfZeroInt(l.NumActiveLengths),
		nilIfZeroF64(l.AvgAltitudeM), nilIfZeroF64(l.MaxAltitudeM), nilIfZeroF64(l.MinAltitudeM),
		// Cycles/Strokes
		l.TotalCycles, l.TotalFatCalories, l.AvgStrokeDistanceM,
		l.FirstLengthIndex, l.AvgFractionalCadence, l.MaxFractionalCadence,
		l.TotalFractionalCycles, l.StrokeCount, l.ZoneCount,
		// Running Dynamics
		l.AvgVerticalOscillationMm, l.AvgStanceTimeMs, l.AvgStanceTimePct,
		l.AvgStanceTimeBalancePct, l.AvgStepLengthMm, l.AvgVerticalRatioPct,
		// Grade
		l.AvgGradePct, l.AvgPosGradePct, l.AvgNegGradePct,
		l.MaxPosGradePct, l.MaxNegGradePct,
		// Vertical Speed
		l.AvgPosVerticalSpeedMs, l.AvgNegVerticalSpeedMs,
		l.MaxPosVerticalSpeedMs, l.MaxNegVerticalSpeedMs, l.AvgVamMs,
		// Temperature Extended
		l.MaxTemperatureC, l.MinTemperatureC,
		l.AvgCoreTemperatureC, l.MinCoreTemperatureC, l.MaxCoreTemperatureC,
		// Pedal Analytics
		l.AvgLeftTorqueEffectivenessPct, l.AvgRightTorqueEffectivenessPct,
		l.AvgLeftPedalSmoothnessPct, l.AvgRightPedalSmoothnessPct,
		l.AvgCombinedPedalSmoothnessPct,
		l.AvgLeftPcoMm, l.AvgRightPcoMm,
		l.AvgLeftPowerPhaseStartDeg, l.AvgLeftPowerPhaseEndDeg,
		l.AvgLeftPowerPhasePeakStartDeg, l.AvgLeftPowerPhasePeakEndDeg,
		l.AvgRightPowerPhaseStartDeg, l.AvgRightPowerPhaseEndDeg,
		l.AvgRightPowerPhasePeakStartDeg, l.AvgRightPowerPhasePeakEndDeg,
		// Power/Cadence by Position
		l.AvgPowerPositionW, l.MaxPowerPositionW,
		l.AvgCadencePosition, l.MaxCadencePosition,
		// Standing/Sitting
		l.TimeStandingS, l.StandCount,
		// L/R Balance
		l.LeftRightBalance,
		// E-Bike
		l.AvgLevMotorPowerW, l.MaxLevMotorPowerW, l.LevBatteryConsumptionPct,
		// Grit/Flow
		l.TotalGrit, l.TotalFlow, l.AvgGrit, l.AvgFlow,
		// Jumps
		l.JumpCount,
		// Scores
		l.PlayerScore, l.OpponentScore,
		// Hemoglobin
		l.AvgTotalHemoglobinConc, l.MinTotalHemoglobinConc, l.MaxTotalHemoglobinConc,
		l.AvgSaturatedHemoglobinPct, l.MinSaturatedHemoglobinPct, l.MaxSaturatedHemoglobinPct,
		// Diving
		l.AvgDepthM, l.MaxDepthM,
		// Respiration
		l.AvgRespirationRate, l.MaxRespirationRate,
		// Altitude Extended
		l.TotalFractionalAscentM, l.TotalFractionalDescentM,
		// Misc
		l.RepetitionNum, l.WktStepIndex, l.EventGroup, l.GpsAccuracyM,
	}
}

// lapScanDest returns the scan destinations of lapColumnsSQL for one lap.
// Missing texts become empty.
func lapScanDest(r *model.LapResponse) []any {
	return []any{
		&r.ID, &r.MessageIndex, &r.StartTime, &r.EndTime,
		(*zeronull.Text)(&r.LapTrigger), (*zeronull.Text)(&r.Sport), (*zeronull.Text)(&r.SubSport),
		&r.TotalElapsedTimeS, &r.TotalTimerTimeS, &r.TotalMovingTimeS,
		&r.TotalDistanceM, &r.TotalAscentM, &r.TotalDescentM, &r.TotalCalories,
		&r.AvgSpeedMS, &r.MaxSpeedMS,
		&r.AvgHeartRate, &r.MaxHeartRate, &r.MinHeartRate,
		&r.AvgCadence, &r.MaxCadence,
		&r.AvgPowerW, &r.MaxPowerW, &r.NormalizedPowerW,
		&r.AvgTemperatureC,
		&r.StartLat, &r.StartLng, &r.EndLat, &r.EndLng,
		&r.TotalWorkJ, (*zeronull.Text)(&r.Intensity), (*zeronull.Text)(&r.SwimStroke),
		&r.NumLengths, &r.NumActiveLengths,
		&r.AvgAltitudeM, &r.MaxAltitudeM, &r.MinAltitudeM,
		// Cycles/Strokes
		&r.TotalCycles, &r.TotalFatCalories, &r.AvgStrokeDistanceM,
		&r.FirstLengthIndex, &r.AvgFractionalCadence, &r.MaxFractionalCadence,
		&r.TotalFractionalCycles, &r.StrokeCount, &r.ZoneCount,
		// Running Dynamics
		&r.AvgVerticalOscillationMm, &r.AvgStanceTimeMs, &r.AvgStanceTimePct,
		&r.AvgStanceTimeBalancePct, &r.AvgStepLengthMm, &r.AvgVerticalRatioPct,
		// Grade
		&r.AvgGradePct, &r.AvgPosGradePct, &r.AvgNegGradePct,
		&r.MaxPosGradePct, &r.MaxNegGradePct,
		// Vertical Speed
		&r.AvgPosVerticalSpeedMs, &r.AvgNegVerticalSpeedMs,
		&r.MaxPosVerticalSpeedMs, &r.MaxNegVerticalSpeedMs, &r.AvgVamMs,
		// Temperature Extended
		&r.MaxTemperatureC, &r.MinTemperatureC,
		&r.AvgCoreTemperatureC, &r.MinCoreTemperatureC, &r.MaxCoreTemperatureC,
		// Pedal Analytics
		&r.AvgLeftTorqueEffectivenessPct, &r.AvgRightTorqueEffectivenessPct,
		&r.AvgLeftPedalSmoothnessPct, &r.AvgRightPedalSmoothnessPct,
		&r.AvgCombinedPedalSmoothnessPct,
		&r.AvgLeftPcoMm, &r.AvgRightPcoMm,
		&r.AvgLeftPowerPhaseStartDeg, &r.AvgLeftPowerPhaseEndDeg,
		&r.AvgLeftPowerPhasePeakStartDeg, &r.AvgLeftPowerPhasePeakEndDeg,
		&r.AvgRightPowerPhaseStartDeg, &r.AvgRightPowerPhaseEndDeg,
		&r.AvgRightPowerPhasePeakStartDeg, &r.AvgRightPowerPhasePeakEndDeg,
		// Power/Cadence by Position
		&r.AvgPowerPositionW, &r.MaxPowerPositionW,
		&r.AvgCadencePosition, &r.MaxCadencePosition,
		// Standing/Sitting
		&r.TimeStandingS, &r.StandCount,
		// L/R Balance
		&r.LeftRightBalance,
		// E-Bike
		&r.AvgLevMotorPowerW, &r.MaxLevMotorPowerW, &r.LevBatteryConsumptionPct,
		// Grit/Flow
		&r.TotalGrit, &r.TotalFlow, &r.AvgGrit, &r.AvgFlow,
		// Jumps
		&r.JumpCount,
		// Scores
		&r.PlayerScore, &r.OpponentScore,
		// Hemoglobin
		&r.AvgTotalHemoglobinConc, &r.MinTotalHemoglobinConc, &r.MaxTotalHemoglobinConc,
		&r.AvgSaturatedHemoglobinPct, &r.MinSaturatedHemoglobinPct, &r.MaxSaturatedHemoglobinPct,
		// Diving
		&r.AvgDepthM, &r.MaxDepthM,
		// Respiration
		&r.AvgRespirationRate, &r.MaxRespirationRate,
		// Altitude Extended
		&r.TotalFractionalAscentM, &r.TotalFractionalDescentM,
		// Misc
		&r.RepetitionNum, &r.WktStepIndex, &r.EventGroup, &r.GpsAccuracyM,
	}
}
