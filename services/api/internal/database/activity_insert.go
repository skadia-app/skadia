package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Standalone recordings and multisport legs use the same positions for
// these measurements, initial counting flags and file metadata.
const recordingMetricAndSourceColumns = `avg_heart_rate, max_heart_rate,
			avg_power_w, max_power_w, normalized_power_w,
			avg_cadence, avg_temperature_c,
			tss, trimp, is_indoor, is_electric, has_gps,
			is_virtual, exclude_from_heatmap, exclude_from_totals,
			start_location, end_location,
			original_filename, original_file_format,
			source, source_device`

// Both INSERTs bind the same first 40 values, including the initial
// heatmap exclusion for a virtual recording. Only the leg has a parent ID.
func recordingInsertArgs(userID string, data *model.ActivityData, extra ...any) []any {
	args := make([]any, 0, 40+len(extra))
	args = append(args,
		userID, nilIfEmpty(data.FileHash), data.SportType, nilIfEmpty(data.SubType), // $1-$4
		nilIfZeroI16(data.FitSportID), nilIfZeroI16(data.FitSubSportID), // $5-$6
		data.StartedAt, nilIfZeroTime(data.EndedAt), nilIfZeroInt(data.ElapsedTimeS), nilIfZeroInt(data.MovingTimeS), // $7-$10
		nilIfZeroF64(data.DistanceM), nilIfZeroF64(data.ElevationGainM), nilIfZeroF64(data.ElevationLossM), // $11-$13
		nilIfZeroF64(data.MaxElevationM), nilIfZeroF64(data.MinElevationM), // $14-$15
		nilIfZeroF64(data.AvgSpeedMS), nilIfZeroF64(data.MaxSpeedMS), // $16-$17
		nilIfZeroF64(data.AvgHeartRate), nilIfZeroInt(data.MaxHeartRate), // $18-$19
		nilIfZeroF64(data.AvgPowerW), nilIfZeroInt(data.MaxPowerW), nilIfZeroF64(data.NormalizedPowerW), // $20-$22
		nilIfZeroF64(data.AvgCadence), nilIfZeroF64(data.AvgTemperatureC), // $23-$24
		nilIfZeroF64(data.TSS), nilIfZeroF64(data.TRIMP), data.IsIndoor, data.IsElectric, data.HasGPS, // $25-$29
		data.IsVirtual, data.IsVirtual, false, // $30-$32 (is_virtual, exclude_from_heatmap=is_virtual, exclude_from_totals=false)
		data.StartLat, data.StartLng, // $33-$34
		data.EndLat, data.EndLng, // $35-$36
		nilIfEmpty(data.OriginalName), nilIfEmpty(data.FileFormat), // $37-$38
		nilIfEmpty(data.Source), nilIfEmpty(data.SourceDevice), // $39-$40
	)
	return append(args, extra...)
}

// InsertActivityTx inserts an activity using an existing pgx.Tx.
// Use this when the insert must participate in a caller-managed transaction.
func (db *DB) InsertActivityTx(ctx context.Context, tx pgx.Tx, userID string, data *model.ActivityData) (*model.Activity, error) {
	return insertActivityOnQuerier(ctx, tx, userID, data)
}

func (db *DB) InsertActivity(ctx context.Context, userID string, data *model.ActivityData) (*model.Activity, error) {
	return insertActivityOnQuerier(ctx, db.Pool, userID, data)
}

func insertActivityOnQuerier(ctx context.Context, q rowQuerier, userID string, data *model.ActivityData) (*model.Activity, error) {
	var id string
	var createdAt, updatedAt time.Time
	var isElectric, isVirtual bool

	err := q.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO activities (
			user_id, file_hash, sport_type, sub_type,
			parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m,
			max_elevation_m, min_elevation_m,
			avg_speed_ms, max_speed_ms,
			%s,
			visibility,
			sport_conflict_pending,
			-- FIT SDK new fields below
			workout_id,
			total_cycles, total_work_j, total_fat_calories, metabolic_calories, total_moving_time_s,
			swim_stroke, pool_length_m, pool_length_unit,
			num_lengths, num_active_lengths, avg_stroke_count, avg_stroke_distance_m,
			stroke_count, zone_count,
			avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
			avg_vertical_oscillation_mm, avg_stance_time_ms, avg_stance_time_pct,
			avg_stance_time_balance_pct, avg_step_length_mm, avg_vertical_ratio_pct,
			avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct, max_pos_grade_pct, max_neg_grade_pct,
			avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
			max_pos_vertical_speed_ms, max_neg_vertical_speed_ms, avg_vam_ms,
			avg_altitude_m, total_fractional_ascent_m, total_fractional_descent_m,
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
			avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
			total_grit, total_flow, avg_grit, avg_flow,
			jump_count,
			max_ball_speed_ms, avg_ball_speed_ms, player_score, opponent_score, opponent_name,
			avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
			avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
			avg_depth_m, max_depth_m, surface_interval_s, dive_number,
			start_cns_pct, end_cns_pct, start_n2_pct, end_n2_pct, o2_toxicity_otu,
			max_respiration_rate, min_respiration_rate, sdrr_hrv_ms,
			min_core_temperature_c, max_core_temperature_c,
			avg_lap_time_s, best_lap_index, num_laps, first_lap_index,
			intensity_factor, left_right_balance, sport_profile_name, sport_index,
			nec_lat, nec_lng, swc_lat, swc_lng,
			is_manual_entry, workout_feel, workout_rpe,
			timezone,
			max_cadence, min_temperature_c, max_temperature_c,
			num_sessions,
			-- VO2max
			vo2max_ml_kg_min, vo2max_calibrated, vo2max_hr_source, vo2max_speed_source,
			-- GPS quality
			gps_accuracy_m,
			-- Suunto Training Load
			suunto_vo2max, suunto_peak_epoc, suunto_recovery_time_h,
			is_commute, import_pending_hash, rule_unavailable_sources, timer_time_s, description
		) VALUES (
			-- Core ($1-$4, parsed reuses $3/$4)
			$1, $2, $3, $4,
			$3, $4,
			-- FIT Sport IDs ($5-$6)
			$5, $6,
			-- Time ($7-$10)
			$7, $8, $9, $10,
			-- Distance / Elevation ($11-$15)
			$11, $12, $13,
			$14, $15,
			-- Speed ($16-$17)
			$16, $17,
			-- Heart Rate ($18-$19)
			$18, $19,
			-- Power ($20-$22)
			$20, $21, $22,
			-- Cadence / Temperature ($23-$24)
			$23, $24,
			-- TSS / TRIMP / Flags ($25-$29)
			$25, $26, $27, $28, $29,
			-- Virtual / Exclude ($30-$32)
			$30, $31, $32,
			-- Start/End Location ($33-$36)
			CASE WHEN ($33::float8 != 0 OR $34::float8 != 0) THEN ST_SetSRID(ST_MakePoint($34::float8, $33::float8), 4326) ELSE NULL END,
			CASE WHEN ($35::float8 != 0 OR $36::float8 != 0) THEN ST_SetSRID(ST_MakePoint($36::float8, $35::float8), 4326) ELSE NULL END,
			-- File / Source ($37-$40)
			$37, $38,
			$39, $40,
			-- Visibility / Conflict ($41-$42)
			$41,
			$42,
			-- FIT SDK: Workout ($43)
			$43,
			-- FIT SDK: Cycles/Work/Calories ($44-$48)
			$44, $45, $46, $47, $48,
			-- FIT SDK: Swimming ($49-$57)
			$49, $50, $51,
			$52, $53, $54, $55,
			$56, $57,
			-- FIT SDK: Fractional Cadence ($58-$60)
			$58, $59, $60,
			-- FIT SDK: Running Dynamics ($61-$66)
			$61, $62, $63,
			$64, $65, $66,
			-- FIT SDK: Grade ($67-$71)
			$67, $68, $69, $70, $71,
			-- FIT SDK: Vertical Speed ($72-$76)
			$72, $73,
			$74, $75, $76,
			-- FIT SDK: Altitude / Fractional ($77-$79)
			$77, $78, $79,
			-- FIT SDK: Pedal Torque/Smoothness ($80-$84)
			$80, $81,
			$82, $83,
			$84,
			-- FIT SDK: PCO ($85-$86)
			$85, $86,
			-- FIT SDK: Power Phase Left ($87-$90)
			$87, $88,
			$89, $90,
			-- FIT SDK: Power Phase Right ($91-$94)
			$91, $92,
			$93, $94,
			-- FIT SDK: Power/Cadence Position ($95-$98)
			$95, $96,
			$97, $98,
			-- FIT SDK: Standing ($99-$100)
			$99, $100,
			-- FIT SDK: LEV/E-Bike ($101-$103)
			$101, $102, $103,
			-- FIT SDK: Grit/Flow ($104-$108)
			$104, $105, $106, $107,
			$108,
			-- FIT SDK: Ball Sports ($109-$113)
			$109, $110, $111, $112, $113,
			-- FIT SDK: Hemoglobin ($114-$119)
			$114, $115, $116,
			$117, $118, $119,
			-- FIT SDK: Diving ($120-$128)
			$120, $121, $122, $123,
			$124, $125, $126, $127, $128,
			-- FIT SDK: Respiration/HRV/Core ($129-$133)
			$129, $130, $131,
			$132, $133,
			-- FIT SDK: Lap Stats ($134-$137)
			$134, $135, $136, $137,
			-- FIT SDK: Intensity/Balance/Profile ($138-$141)
			$138, $139, $140, $141,
			-- Bounding Box ($142-$145)
			$142, $143, $144, $145,
			-- Manual / Workout ($146-$148)
			$146, $147, $148,
			-- Timezone ($149)
			$149,
			-- Max cadence / Min+Max temperature ($150-$152)
			$150, $151, $152,
			-- NumSessions ($153)
			$153,
			-- VO2max ($154-$157)
			$154, $155, $156, $157,
			-- GPS quality ($158)
			$158,
			-- Suunto Training Load ($159-$161)
			$159, $160, $161,
			-- Importer/runtime modifier ($162)
			$162, $163, $164, $165, $166
		)
		RETURNING id, is_electric, is_virtual, created_at, updated_at`, recordingMetricAndSourceColumns),
		recordingInsertArgs(userID, data,
			visibilityOrDefault(data.Visibility), // $41
			data.SportConflictPending,            // $42
			// FIT SDK new fields
			data.WorkoutID,                                                                                          // $43
			data.TotalCycles, data.TotalWorkJ, data.TotalFatCalories, data.MetabolicCalories, data.TotalMovingTimeS, // $44-$48
			data.SwimStroke, data.PoolLengthM, data.PoolLengthUnit, // $49-$51
			data.NumLengths, data.NumActiveLengths, data.AvgStrokeCount, data.AvgStrokeDistanceM, // $52-$55
			data.StrokeCount, data.ZoneCount, // $56-$57
			data.AvgFractionalCadence, data.MaxFractionalCadence, data.TotalFractionalCycles, // $58-$60
			data.AvgVerticalOscillationMm, data.AvgStanceTimeMs, data.AvgStanceTimePct, // $61-$63
			data.AvgStanceTimeBalancePct, data.AvgStepLengthMm, data.AvgVerticalRatioPct, // $64-$66
			data.AvgGradePct, data.AvgPosGradePct, data.AvgNegGradePct, data.MaxPosGradePct, data.MaxNegGradePct, // $67-$71
			data.AvgPosVerticalSpeedMs, data.AvgNegVerticalSpeedMs, // $72-$73
			data.MaxPosVerticalSpeedMs, data.MaxNegVerticalSpeedMs, data.AvgVamMs, // $74-$76
			data.AvgAltitudeM, data.TotalFractionalAscentM, data.TotalFractionalDescentM, // $77-$79
			data.AvgLeftTorqueEffectivenessPct, data.AvgRightTorqueEffectivenessPct, // $80-$81
			data.AvgLeftPedalSmoothnessPct, data.AvgRightPedalSmoothnessPct, // $82-$83
			data.AvgCombinedPedalSmoothnessPct,    // $84
			data.AvgLeftPcoMm, data.AvgRightPcoMm, // $85-$86
			data.AvgLeftPowerPhaseStartDeg, data.AvgLeftPowerPhaseEndDeg, // $87-$88
			data.AvgLeftPowerPhasePeakStartDeg, data.AvgLeftPowerPhasePeakEndDeg, // $89-$90
			data.AvgRightPowerPhaseStartDeg, data.AvgRightPowerPhaseEndDeg, // $91-$92
			data.AvgRightPowerPhasePeakStartDeg, data.AvgRightPowerPhasePeakEndDeg, // $93-$94
			data.AvgPowerPositionW, data.MaxPowerPositionW, // $95-$96
			data.AvgCadencePosition, data.MaxCadencePosition, // $97-$98
			data.TimeStandingS, data.StandCount, // $99-$100
			data.AvgLevMotorPowerW, data.MaxLevMotorPowerW, data.LevBatteryConsumptionPct, // $101-$103
			data.TotalGrit, data.TotalFlow, data.AvgGrit, data.AvgFlow, // $104-$107
			data.JumpCount,                                                                                    // $108
			data.MaxBallSpeedMs, data.AvgBallSpeedMs, data.PlayerScore, data.OpponentScore, data.OpponentName, // $109-$113
			data.AvgTotalHemoglobinConc, data.MinTotalHemoglobinConc, data.MaxTotalHemoglobinConc, // $114-$116
			data.AvgSaturatedHemoglobinPct, data.MinSaturatedHemoglobinPct, data.MaxSaturatedHemoglobinPct, // $117-$119
			data.AvgDepthM, data.MaxDepthM, data.SurfaceIntervalS, data.DiveNumber, // $120-$123
			data.StartCnsPct, data.EndCnsPct, data.StartN2Pct, data.EndN2Pct, data.O2ToxicityOtu, // $124-$128
			data.MaxRespirationRate, data.MinRespirationRate, data.SdrrHrvMs, // $129-$131
			data.MinCoreTemperatureC, data.MaxCoreTemperatureC, // $132-$133
			data.AvgLapTimeS, data.BestLapIndex, data.NumLaps, data.FirstLapIndex, // $134-$137
			data.IntensityFactor, data.LeftRightBalance, data.SportProfileName, data.SportIndex, // $138-$141
			data.NecLat, data.NecLng, data.SwcLat, data.SwcLng, // $142-$145
			data.IsManualEntry, nilIfZeroInt(data.WorkoutFeel), nilIfZeroInt(data.WorkoutRpe), // $146-$148
			nilIfEmpty(data.Timezone),                                                 // $149
			nilIfZeroInt(data.MaxCadence), data.MinTemperatureC, data.MaxTemperatureC, // $150-$152
			nilIfZeroInt(data.NumSessions),                                                         // $153
			data.Vo2MaxMlKgMin, data.Vo2MaxCalibrated, data.Vo2MaxHrSource, data.Vo2MaxSpeedSource, // $154-$157
			nilIfZeroInt(data.GpsAccuracyM),                                  // $158
			data.SuuntoVO2max, data.SuuntoPeakEPOC, data.SuuntoRecoveryTimeH, // $159-$161
			data.IsCommute, nilIfEmpty(data.ImportPendingHash), initialRuleSources(data.ImportPendingHash), // $162-$164
			data.TimerTimeS, nilIfEmpty(data.Description), // $165-$166
		)...,
	).Scan(&id, &isElectric, &isVirtual, &createdAt, &updatedAt)
	if err != nil {
		return nil, fmt.Errorf("insert activity: %w", err)
	}
	if err := persistActivitySessionMetrics(ctx, q, id, data); err != nil {
		return nil, err
	}

	act := &model.Activity{
		ID:                   id,
		UserID:               userID,
		SportType:            data.SportType,
		SubType:              ptrString(data.SubType),
		Source:               ptrString(data.Source),
		SourceDevice:         ptrString(data.SourceDevice),
		IsElectric:           isElectric,
		IsVirtual:            isVirtual,
		IsCommute:            data.IsCommute,
		ExcludeFromHeatmap:   isVirtual,
		Counting:             model.LegacyCounting(false, isVirtual),
		IsIndoor:             data.IsIndoor,
		IsManualEntry:        data.IsManualEntry,
		HasGPS:               data.HasGPS,
		NeedsClassification:  data.SportType == "unknown",
		OriginalFilename:     ptrString(data.OriginalName),
		Visibility:           visibilityOrDefault(data.Visibility),
		EnrichmentStatus:     "pending",
		CreatedAt:            createdAt,
		UpdatedAt:            updatedAt,
		SportConflictPending: data.SportConflictPending,
	}
	setActivitySessionMetricFields(act, data)
	if data.NumSessions > 0 {
		ns := data.NumSessions
		act.NumSessions = &ns
	}
	return act, nil
}

func persistActivitySessionMetrics(ctx context.Context, q rowQuerier, activityID string, data *model.ActivityData) error {
	if !hasActivitySessionMetrics(data) {
		return nil
	}
	_, err := q.Exec(ctx, `
		UPDATE activities SET
			total_calories = $2,
			min_heart_rate = $3,
			aerobic_training_effect = $4,
			anaerobic_training_effect = $5,
			training_load_peak = $6,
			avg_spo2_pct = $7,
			avg_respiration_rate = $8,
			avg_stress_level = $9,
			session_rmssd_ms = $10,
			avg_core_temperature_c = $11,
			threshold_power_w = $12
		WHERE id = $1`,
		activityID,
		sessionIntMetric(data.TotalCalories, data.TotalCaloriesValid),
		sessionIntMetric(data.MinHeartRate, data.MinHeartRateValid),
		sessionF64Metric(data.AerobicTrainingEffect, data.AerobicTrainingEffectValid),
		sessionF64Metric(data.AnaerobicTrainingEffect, data.AnaerobicTrainingEffectValid),
		sessionF64Metric(data.TrainingLoadPeak, data.TrainingLoadPeakValid),
		sessionIntMetric(data.AvgSpo2Pct, data.AvgSpo2PctValid),
		sessionF64Metric(data.AvgRespirationRate, data.AvgRespirationRateValid),
		sessionIntMetric(data.AvgStressLevel, data.AvgStressLevelValid),
		sessionIntMetric(data.SessionRmssdMs, data.SessionRmssdMsValid),
		sessionF64Metric(data.AvgCoreTemperatureC, data.AvgCoreTemperatureCValid),
		sessionIntMetric(data.ThresholdPowerW, data.ThresholdPowerWValid),
	)
	if err != nil {
		return fmt.Errorf("persist activity session metrics: %w", err)
	}
	return nil
}

func hasActivitySessionMetrics(data *model.ActivityData) bool {
	return data.TotalCaloriesValid ||
		data.MinHeartRateValid ||
		data.AerobicTrainingEffectValid ||
		data.AnaerobicTrainingEffectValid ||
		data.TrainingLoadPeakValid ||
		data.AvgSpo2PctValid ||
		data.AvgRespirationRateValid ||
		data.AvgStressLevelValid ||
		data.SessionRmssdMsValid ||
		data.AvgCoreTemperatureCValid ||
		data.ThresholdPowerWValid ||
		data.TotalCalories != 0 ||
		data.MinHeartRate != 0 ||
		data.AerobicTrainingEffect != 0 ||
		data.AnaerobicTrainingEffect != 0 ||
		data.TrainingLoadPeak != 0 ||
		data.AvgSpo2Pct != 0 ||
		data.AvgRespirationRate != 0 ||
		data.AvgStressLevel != 0 ||
		data.SessionRmssdMs != 0 ||
		data.AvgCoreTemperatureC != 0 ||
		data.ThresholdPowerW != 0
}

func setActivitySessionMetricFields(act *model.Activity, data *model.ActivityData) {
	act.StartedAt = data.StartedAt
	act.EndedAt = nilIfZeroTime(data.EndedAt)
	act.ElapsedTimeS = &data.ElapsedTimeS
	act.TimerTimeS = data.TimerTimeS
	act.MovingTimeS = &data.MovingTimeS
	act.TotalCalories = sessionIntMetric(data.TotalCalories, data.TotalCaloriesValid)
	act.MinHeartRate = sessionIntMetric(data.MinHeartRate, data.MinHeartRateValid)
	act.AerobicTrainingEffect = sessionF64Metric(data.AerobicTrainingEffect, data.AerobicTrainingEffectValid)
	act.AnaerobicTrainingEffect = sessionF64Metric(data.AnaerobicTrainingEffect, data.AnaerobicTrainingEffectValid)
	act.TrainingLoadPeak = sessionF64Metric(data.TrainingLoadPeak, data.TrainingLoadPeakValid)
	act.AvgSpo2Pct = sessionIntMetric(data.AvgSpo2Pct, data.AvgSpo2PctValid)
	act.AvgRespirationRate = sessionF64Metric(data.AvgRespirationRate, data.AvgRespirationRateValid)
	act.AvgStressLevel = sessionIntMetric(data.AvgStressLevel, data.AvgStressLevelValid)
	act.SessionRmssdMs = sessionIntMetric(data.SessionRmssdMs, data.SessionRmssdMsValid)
	act.AvgCoreTemperatureC = sessionF64Metric(data.AvgCoreTemperatureC, data.AvgCoreTemperatureCValid)
	act.ThresholdPowerW = sessionIntMetric(data.ThresholdPowerW, data.ThresholdPowerWValid)
}

func sessionIntMetric(v int, valid bool) *int {
	if valid {
		return &v
	}
	return nilIfZeroInt(v)
}

func sessionF64Metric(v float64, valid bool) *float64 {
	if valid {
		return &v
	}
	return nilIfZeroF64(v)
}

// ImportRuleSources are invalid until the corresponding import step has
// committed. Direct inserts outside the import pipeline keep their defaults.
func ImportRuleSources() []string {
	return []string{"light", "recorder", "sensors", "laps", "segments", "weather", "load", "geo", "summits", "borders", "surfaces", "stops", "ascents", "intervals", "lift", "totals", "stage1"}
}

// recordingRuleSources are those of ImportRuleSources that the background job
// derives from the stored recording. Place names ("geo") come along if it has
// GPS. The load is not among them: a copied one counts until it is recomputed.
var recordingRuleSources = []string{"stops", "ascents", "intervals", "lift", "segments", "laps", "summits", "borders", "surfaces"}

func initialRuleSources(pending string) []string {
	if pending == "" {
		return []string{}
	}
	return ImportRuleSources()
}
