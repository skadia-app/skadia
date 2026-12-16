package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) GetActivity(ctx context.Context, id string) (*model.Activity, error) {
	return getActivity(ctx, db.Pool, id)
}

func getActivity(ctx context.Context, q rowQuerier, id string) (*model.Activity, error) {
	var a model.Activity
	var sportConflictMeta []byte

	activityTitleSQL := ActivityDisplayTitleSQL("a")
	err := q.QueryRow(ctx, `
		SELECT
			a.id, a.user_id, a.file_hash, a.import_pending_hash, a.file_id, a.title, NULLIF(`+activityTitleSQL+`, ''), a.title_auto, a.description,
			a.sport_type, a.sub_type, a.fit_sport_id, a.fit_sub_sport_id, a.is_electric,
			a.is_virtual, a.is_commute, a.exclude_from_heatmap, a.exclude_from_stats,
			a.started_at, a.ended_at, a.elapsed_time_s, a.moving_time_s,
				a.distance_m, a.elevation_gain_m, a.elevation_loss_m,
				a.max_elevation_m, a.min_elevation_m,
				a.avg_speed_ms, a.max_speed_ms,
				a.avg_heart_rate, a.max_heart_rate, a.min_heart_rate,
			a.avg_power_w, a.max_power_w, a.normalized_power_w,
			a.avg_cadence, a.avg_temperature_c,
			a.min_temperature_c, a.max_temperature_c, a.max_cadence,
			a.tss, a.trimp,
			a.total_calories,
			a.aerobic_training_effect, a.anaerobic_training_effect,
			a.training_load_peak,
			a.avg_spo2_pct, a.avg_respiration_rate, a.avg_stress_level,
			a.session_rmssd_ms, a.avg_core_temperature_c, a.threshold_power_w,
			COALESCE(a.is_indoor, false),
			a.source, a.source_device,
			a.tags, a.visibility, COALESCE(a.hide_map, false), a.data_visibility, a.enrichment_status, a.original_filename, a.original_file_format,
			a.start_city, a.end_city, a.start_state, a.start_country, a.start_country_code,
			a.end_country, a.end_country_code, a.location_country, a.location_country_code, a.visited_country_codes,
			COALESCE(a.is_round_trip, false), a.intensity, a.time_of_day, a.sunrise_at, a.sunset_at,
			(SELECT aga.gear_id FROM activity_gear_assignments aga
			 WHERE aga.activity_id = a.id AND aga.role_key = 'primary' LIMIT 1) AS gear_id,
			a.created_at, a.updated_at,
			a.has_gps,
			a.location_lat, a.location_lng,
			a.lift_count, a.lift_distance_m, a.lift_ascent_m, a.lift_descent_m, a.lift_duration_s,
			a.exclude_lift_subtraction,
			a.lifts_acknowledged_at,
			a.lift_detection_osm_override,
			a.lift_detection_heuristic_override,
			COALESCE(a.elevation_source, 'device'),
			COALESCE(a.distance_source, 'device'),
			a.parent_id,
			a.garmin_activity_id, a.strava_activity_id, a.komoot_tour_id,
		a.sport_conflict_pending,
		iq.metadata AS sport_conflict_meta,
		a.recording_device_id,
		COALESCE(rd.custom_name, rd.product_name) AS recording_device_name,
		ST_Y(a.start_location) AS start_lat,
		ST_X(a.start_location) AS start_lon,
		ST_Y(a.end_location) AS end_lat,
		ST_X(a.end_location) AS end_lon,
		-- FIT SDK extended fields
		a.workout_id,
		a.total_cycles, a.total_work_j, a.total_fat_calories, a.metabolic_calories, a.total_moving_time_s,
		a.swim_stroke, a.pool_length_m, a.pool_length_unit,
		a.num_lengths, a.num_active_lengths, a.avg_stroke_count, a.avg_stroke_distance_m,
		a.stroke_count, a.zone_count,
		a.avg_fractional_cadence, a.max_fractional_cadence, a.total_fractional_cycles,
		a.avg_vertical_oscillation_mm, a.avg_stance_time_ms, a.avg_stance_time_pct,
		a.avg_stance_time_balance_pct, a.avg_step_length_mm, a.avg_vertical_ratio_pct,
		a.avg_grade_pct, a.avg_pos_grade_pct, a.avg_neg_grade_pct, a.max_pos_grade_pct, a.max_neg_grade_pct,
		a.avg_pos_vertical_speed_ms, a.avg_neg_vertical_speed_ms,
		a.max_pos_vertical_speed_ms, a.max_neg_vertical_speed_ms, a.avg_vam_ms,
		a.avg_altitude_m, a.total_fractional_ascent_m, a.total_fractional_descent_m,
		a.avg_left_torque_effectiveness_pct, a.avg_right_torque_effectiveness_pct,
		a.avg_left_pedal_smoothness_pct, a.avg_right_pedal_smoothness_pct,
		a.avg_combined_pedal_smoothness_pct,
		a.avg_left_pco_mm, a.avg_right_pco_mm,
		a.avg_left_power_phase_start_deg, a.avg_left_power_phase_end_deg,
		a.avg_left_power_phase_peak_start_deg, a.avg_left_power_phase_peak_end_deg,
		a.avg_right_power_phase_start_deg, a.avg_right_power_phase_end_deg,
		a.avg_right_power_phase_peak_start_deg, a.avg_right_power_phase_peak_end_deg,
		a.avg_power_position_w, a.max_power_position_w,
		a.avg_cadence_position, a.max_cadence_position,
		a.time_standing_s, a.stand_count,
		a.avg_lev_motor_power_w, a.max_lev_motor_power_w, a.lev_battery_consumption_pct,
		a.total_grit, a.total_flow, a.avg_grit, a.avg_flow,
		a.jump_count,
		a.max_ball_speed_ms, a.avg_ball_speed_ms, a.player_score, a.opponent_score, a.opponent_name,
		a.avg_total_hemoglobin_conc, a.min_total_hemoglobin_conc, a.max_total_hemoglobin_conc,
		a.avg_saturated_hemoglobin_pct, a.min_saturated_hemoglobin_pct, a.max_saturated_hemoglobin_pct,
		a.avg_depth_m, a.max_depth_m, a.surface_interval_s, a.dive_number,
		a.start_cns_pct, a.end_cns_pct, a.start_n2_pct, a.end_n2_pct, a.o2_toxicity_otu,
		a.max_respiration_rate, a.min_respiration_rate, a.sdrr_hrv_ms,
		a.min_core_temperature_c, a.max_core_temperature_c,
		a.avg_lap_time_s, a.best_lap_index, a.num_laps, a.first_lap_index,
		a.intensity_factor, a.left_right_balance, a.sport_profile_name, a.sport_index,
		a.nec_lat, a.nec_lng, a.swc_lat, a.swc_lng,
		COALESCE(a.title_is_manual, false),
		COALESCE(a.sport_type_is_manual, false),
		a.is_manual_entry, a.workout_feel, a.workout_rpe,
		a.timezone,
		a.num_sessions,
		a.vo2max_ml_kg_min, a.vo2max_calibrated, a.vo2max_hr_source, a.vo2max_speed_source,
		a.gps_accuracy_m,
		a.is_group_secondary,
		rgm.group_id,
		a.running_form_duty_factor, a.running_form_vertical_ratio, a.running_form_gct_asymmetry_pct,
		a.running_form_fatigue_duty, a.running_form_fatigue_vr, a.running_form_tier,
		a.suunto_vo2max, a.suunto_peak_epoc, a.suunto_recovery_time_h,
		COALESCE(at.point_count, 0),
		COALESCE(at.is_high_rate, false)
		FROM activities a
		LEFT JOIN LATERAL (
			SELECT metadata FROM import_queue iq
			WHERE iq.queue_type = 'sport_conflict'
			  AND iq.status = 'pending'
			  AND (iq.metadata->>'activity_id') = a.id::text
			  AND iq.user_id = a.user_id
			LIMIT 1
		) iq ON true
		LEFT JOIN devices rd ON rd.id = a.recording_device_id
		LEFT JOIN recording_group_members rgm ON rgm.activity_id = a.id
		LEFT JOIN activity_tracks at ON at.activity_id = a.id
		WHERE a.id = $1`, id,
	).Scan(
		&a.ID, &a.UserID, &a.FileHash, &a.ImportPendingHash, &a.FileID, &a.Title, &a.DisplayTitle, &a.TitleAuto, &a.Description,
		&a.SportType, &a.SubType, &a.FitSportID, &a.FitSubSportID, &a.IsElectric,
		&a.IsVirtual, &a.IsCommute, &a.ExcludeFromHeatmap, &a.ExcludeFromStats,
		&a.StartedAt, &a.EndedAt, &a.ElapsedTimeS, &a.MovingTimeS,
		&a.DistanceM, &a.ElevationGainM, &a.ElevationLossM,
		&a.MaxElevationM, &a.MinElevationM,
		&a.AvgSpeedMS, &a.MaxSpeedMS,
		&a.AvgHeartRate, &a.MaxHeartRate, &a.MinHeartRate,
		&a.AvgPowerW, &a.MaxPowerW, &a.NormalizedPowerW,
		&a.AvgCadence, &a.AvgTemperatureC,
		&a.MinTemperatureC, &a.MaxTemperatureC, &a.MaxCadence,
		&a.TSS, &a.TRIMP,
		&a.TotalCalories,
		&a.AerobicTrainingEffect, &a.AnaerobicTrainingEffect,
		&a.TrainingLoadPeak,
		&a.AvgSpo2Pct, &a.AvgRespirationRate, &a.AvgStressLevel,
		&a.SessionRmssdMs, &a.AvgCoreTemperatureC, &a.ThresholdPowerW,
		&a.IsIndoor,
		&a.Source, &a.SourceDevice,
		&a.Tags, &a.Visibility, &a.HideMap, &a.DataVisibility, &a.EnrichmentStatus, &a.OriginalFilename, &a.OriginalFileFormat,
		&a.StartCity, &a.EndCity, &a.StartState, &a.StartCountry, &a.StartCountryCode,
		&a.EndCountry, &a.EndCountryCode, &a.LocationCountry, &a.LocationCountryCode, &a.VisitedCountryCodes,
		&a.IsRoundTrip, &a.Intensity, &a.TimeOfDay, &a.SunriseAt, &a.SunsetAt, &a.GearID,
		&a.CreatedAt, &a.UpdatedAt,
		&a.HasGPS,
		&a.LocationLat, &a.LocationLng,
		&a.LiftCount, &a.LiftDistanceM, &a.LiftAscentM, &a.LiftDescentM, &a.LiftDurationS,
		&a.ExcludeLiftSubtraction,
		&a.LiftsAcknowledgedAt,
		&a.LiftDetectionOSMOverride,
		&a.LiftDetectionHeuristicOverride,
		&a.ElevationSource,
		&a.DistanceSource,
		&a.ParentID,
		&a.GarminActivityID, &a.StravaActivityID, &a.KomootTourID,
		&a.SportConflictPending,
		&sportConflictMeta,
		&a.RecordingDeviceID,
		&a.RecordingDeviceName,
		&a.StartLat, &a.StartLon, &a.EndLat, &a.EndLon,
		// FIT SDK extended fields
		&a.WorkoutID,
		&a.TotalCycles, &a.TotalWorkJ, &a.TotalFatCalories, &a.MetabolicCalories, &a.TotalMovingTimeS,
		&a.SwimStroke, &a.PoolLengthM, &a.PoolLengthUnit,
		&a.NumLengths, &a.NumActiveLengths, &a.AvgStrokeCount, &a.AvgStrokeDistanceM,
		&a.StrokeCount, &a.ZoneCount,
		&a.AvgFractionalCadence, &a.MaxFractionalCadence, &a.TotalFractionalCycles,
		&a.AvgVerticalOscillationMm, &a.AvgStanceTimeMs, &a.AvgStanceTimePct,
		&a.AvgStanceTimeBalancePct, &a.AvgStepLengthMm, &a.AvgVerticalRatioPct,
		&a.AvgGradePct, &a.AvgPosGradePct, &a.AvgNegGradePct, &a.MaxPosGradePct, &a.MaxNegGradePct,
		&a.AvgPosVerticalSpeedMs, &a.AvgNegVerticalSpeedMs,
		&a.MaxPosVerticalSpeedMs, &a.MaxNegVerticalSpeedMs, &a.AvgVamMs,
		&a.AvgAltitudeM, &a.TotalFractionalAscentM, &a.TotalFractionalDescentM,
		&a.AvgLeftTorqueEffectivenessPct, &a.AvgRightTorqueEffectivenessPct,
		&a.AvgLeftPedalSmoothnessPct, &a.AvgRightPedalSmoothnessPct,
		&a.AvgCombinedPedalSmoothnessPct,
		&a.AvgLeftPcoMm, &a.AvgRightPcoMm,
		&a.AvgLeftPowerPhaseStartDeg, &a.AvgLeftPowerPhaseEndDeg,
		&a.AvgLeftPowerPhasePeakStartDeg, &a.AvgLeftPowerPhasePeakEndDeg,
		&a.AvgRightPowerPhaseStartDeg, &a.AvgRightPowerPhaseEndDeg,
		&a.AvgRightPowerPhasePeakStartDeg, &a.AvgRightPowerPhasePeakEndDeg,
		&a.AvgPowerPositionW, &a.MaxPowerPositionW,
		&a.AvgCadencePosition, &a.MaxCadencePosition,
		&a.TimeStandingS, &a.StandCount,
		&a.AvgLevMotorPowerW, &a.MaxLevMotorPowerW, &a.LevBatteryConsumptionPct,
		&a.TotalGrit, &a.TotalFlow, &a.AvgGrit, &a.AvgFlow,
		&a.JumpCount,
		&a.MaxBallSpeedMs, &a.AvgBallSpeedMs, &a.PlayerScore, &a.OpponentScore, &a.OpponentName,
		&a.AvgTotalHemoglobinConc, &a.MinTotalHemoglobinConc, &a.MaxTotalHemoglobinConc,
		&a.AvgSaturatedHemoglobinPct, &a.MinSaturatedHemoglobinPct, &a.MaxSaturatedHemoglobinPct,
		&a.AvgDepthM, &a.MaxDepthM, &a.SurfaceIntervalS, &a.DiveNumber,
		&a.StartCnsPct, &a.EndCnsPct, &a.StartN2Pct, &a.EndN2Pct, &a.O2ToxicityOtu,
		&a.MaxRespirationRate, &a.MinRespirationRate, &a.SdrrHrvMs,
		&a.MinCoreTemperatureC, &a.MaxCoreTemperatureC,
		&a.AvgLapTimeS, &a.BestLapIndex, &a.NumLaps, &a.FirstLapIndex,
		&a.IntensityFactor, &a.LeftRightBalance, &a.SportProfileName, &a.SportIndex,
		&a.NecLat, &a.NecLng, &a.SwcLat, &a.SwcLng,
		&a.TitleIsManual,
		&a.SportTypeIsManual,
		&a.IsManualEntry, &a.WorkoutFeel, &a.WorkoutRpe,
		&a.Timezone,
		&a.NumSessions,
		&a.Vo2MaxMlKgMin, &a.Vo2MaxCalibrated, &a.Vo2MaxHrSource, &a.Vo2MaxSpeedSource,
		&a.GpsAccuracyM,
		&a.IsGroupSecondary,
		&a.RecordingGroupID,
		&a.RunningFormDutyFactor, &a.RunningFormVerticalRatio, &a.RunningFormGCTAsymmetry,
		&a.RunningFormFatigueDuty, &a.RunningFormFatigueVR, &a.RunningFormTier,
		&a.SuuntoVO2max, &a.SuuntoPeakEPOC, &a.SuuntoRecoveryTimeH,
		&a.TrackPointCount,
		&a.HasHighRateTrack,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get activity: %w", err)
	}
	a.NeedsClassification = a.SportType == "unknown"
	if a.Tags == nil {
		a.Tags = []string{}
	}
	if a.DataVisibility == nil {
		a.DataVisibility = map[string]any{}
	}
	if sportConflictMeta != nil && a.SportConflictPending {
		var meta model.SportConflictMeta
		if json.Unmarshal(sportConflictMeta, &meta) == nil && meta.FileSport != "" {
			a.SportConflictMeta = &meta
		}
	}
	return &a, nil
}

// GetActivityWithWeather returns an activity by ID, including its weather readings.
func (db *DB) GetActivityWithWeather(ctx context.Context, id string) (*model.Activity, error) {
	a, err := db.GetActivity(ctx, id)
	if err != nil || a == nil {
		return a, err
	}
	readings, err := db.GetWeatherReadings(ctx, id)
	if err != nil {
		return a, nil // best-effort: return activity without weather on error
	}
	a.WeatherReadings = readings
	return a, nil
}

func (db *DB) DeleteActivity(ctx context.Context, userID, id string) error {
	// Clean up any pending sport conflict queue entries for this activity
	_ = db.ResolveImportQueueByActivity(ctx, userID, id)

	// Snapshot group flags and delete in one transaction so the refresh sees
	// exactly the group state the delete started from.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete activity: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Custom plans keep the cascade to activity_streams a direct delete of the
	// activity's compressed batches (see forceCustomPlanTx).
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, []string{id})
	// Activities whose value decisions use the deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	recheckUsers, err := enqueueValueDecisionDependentsTx(ctx, tx, userID, []string{id})
	if err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	result, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrActivityNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete activity: commit: %w", err)
	}
	db.refreshGroupsAfterActivityDelete(userID, []string{id}, groupFlags)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// DeleteMultisportParent deletes the multisport group parent parentID of
// userID. The caller releases the group's children first. A parent that no
// longer exists is not an error.
func (db *DB) DeleteMultisportParent(ctx context.Context, userID, parentID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete multisport parent: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// The parent has no stream rows, but the cascade still runs per chunk of
	// activity_streams; custom plans keep it from decompressing them.
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return fmt.Errorf("delete multisport parent: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM activities WHERE id = $1 AND user_id = $2 AND sport_type = 'multisport'`,
		parentID, userID); err != nil {
		return fmt.Errorf("delete multisport parent: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete multisport parent: commit: %w", err)
	}
	return nil
}

// refreshGroupsAfterActivityDelete schedules the refresh of gear totals and
// heatmap rows for remaining recording group members whose is_group_secondary
// flag changed because a deleted activity left its group (the membership
// trigger dissolves groups below two members or picks a new primary). The
// deletion itself has already succeeded, so the refresh runs detached and
// failures are logged.
func (db *DB) refreshGroupsAfterActivityDelete(userID string, deletedIDs []string, before RecordingGroupFlagSnapshot) {
	db.ScheduleRecordingGroupFlagRefresh(before, "source", "delete activity", "deleted_activity_ids", deletedIDs)
}

func (db *DB) ActivityOwnedBy(ctx context.Context, activityID, userID string) (bool, error) {
	if strings.TrimSpace(userID) == "" {
		return false, fmt.Errorf("userID must not be empty")
	}
	var owned bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1 AND user_id = $2)`,
		activityID, userID,
	).Scan(&owned); err != nil {
		return false, err
	}
	return owned, nil
}

// DeleteActivities deletes multiple activities by ID that belong to the given user.
// Returns the number of rows deleted. Activities not owned by userID are silently ignored.
func (db *DB) DeleteActivities(ctx context.Context, userID string, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	// userID is $1; activity IDs start at $2
	args := make([]any, 0, len(ids)+1)
	args = append(args, userID)
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		args = append(args, id)
		placeholders[i] = fmt.Sprintf("$%d", i+2)
	}
	// Clean up sport conflict queue entries for the deleted activities
	cleanArgs := make([]any, 0, len(ids)+1)
	cleanArgs = append(cleanArgs, userID)
	cleanPlaceholders := make([]string, len(ids))
	for i, id := range ids {
		cleanArgs = append(cleanArgs, id)
		cleanPlaceholders[i] = fmt.Sprintf("metadata->>'activity_id' = $%d", i+2)
	}
	cleanQuery := fmt.Sprintf(
		`UPDATE import_queue SET status = 'resolved', resolved_at = NOW()
		 WHERE user_id = $1 AND queue_type = 'sport_conflict' AND status = 'pending'
		 AND (%s)`,
		strings.Join(cleanPlaceholders, " OR "))
	if _, cleanErr := db.Pool.Exec(ctx, cleanQuery, cleanArgs...); cleanErr != nil {
		slog.Warn("delete activities: failed to clean sport conflict queue", "error", cleanErr)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete activities: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, ids)
	// Activities whose value decisions use a deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	recheckUsers, err := enqueueValueDecisionDependentsTx(ctx, tx, userID, ids)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}

	query := fmt.Sprintf(`DELETE FROM activities WHERE user_id = $1 AND id IN (%s)`,
		strings.Join(placeholders, ", "))
	result, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete activities: commit: %w", err)
	}
	db.refreshGroupsAfterActivityDelete(userID, ids, groupFlags)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return result.RowsAffected(), nil
}
