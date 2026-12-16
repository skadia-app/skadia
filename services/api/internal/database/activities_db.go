package database

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func (db *DB) CheckDuplicate(ctx context.Context, userID, fileHash string) (*model.Activity, error) {
	row := db.Pool.QueryRow(ctx,
		`SELECT id, sport_type, started_at FROM activities WHERE user_id = $1 AND file_hash = $2 LIMIT 1`,
		userID, fileHash,
	)
	var a model.Activity
	err := row.Scan(&a.ID, &a.SportType, &a.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check duplicate: %w", err)
	}
	return &a, nil
}

func (db *DB) CheckTimeOverlap(ctx context.Context, userID string, startedAt, endedAt time.Time) (*model.Activity, error) {
	row := db.Pool.QueryRow(ctx,
		`SELECT id, sport_type, started_at FROM activities
		 WHERE user_id = $1
		   AND started_at < $3
		   AND ended_at > $2
		 LIMIT 1`,
		userID, startedAt, endedAt,
	)
	var a model.Activity
	err := row.Scan(&a.ID, &a.SportType, &a.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check time overlap: %w", err)
	}
	return &a, nil
}

// rowQuerier abstracts pgxpool.Pool and pgx.Tx for InsertActivity.
type rowQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Querier is implemented by both *pgxpool.Pool and pgx.Tx.
// Use it to pass either a pool or a transaction to functions that execute SQL.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// SetReplacedFileIdentity records the file a re-import replaced the
// activity with. The file hash is stored so later re-imports recognise the
// replacing file; it is kept when another activity of the user already holds
// it (unique per user), so the replace itself never fails on it. Format and
// filename are recorded only for activities without a stored original: an
// existing file_id keeps describing the stored file until post-processing
// links the newly stored original (LinkActivityOriginalFile). Empty values
// keep the stored ones.
func (db *DB) SetReplacedFileIdentity(ctx context.Context, id, fileHash, format, filename string) error {
	return setReplacedFileIdentity(ctx, db.Pool, id, fileHash, format, filename)
}

func setReplacedFileIdentity(ctx context.Context, q Querier, id, fileHash, format, filename string) error {
	_, err := q.Exec(ctx, `
  UPDATE activities a SET
   import_pending_hash = $2,
			file_hash = CASE
				WHEN $2::text IS NULL THEN a.file_hash
				WHEN EXISTS (SELECT 1 FROM activities o
				             WHERE o.user_id = a.user_id AND o.file_hash = $2 AND o.id <> a.id) THEN a.file_hash
				ELSE $2 END,
			original_file_format = CASE WHEN a.file_id IS NULL
				THEN COALESCE($3, a.original_file_format) ELSE a.original_file_format END,
			original_filename = CASE WHEN a.file_id IS NULL
				THEN COALESCE($4, a.original_filename) ELSE a.original_filename END
		WHERE a.id = $1`,
		id, nilIfEmpty(fileHash), nilIfEmpty(format), nilIfEmpty(filename),
	)
	if err != nil {
		return fmt.Errorf("set replaced file identity: %w", err)
	}
	return nil
}

// CompleteActivityImport consumes the exact pending attempt under the
// post-process lock (or the recording lock for an aggregate).
func (db *DB) CompleteActivityImport(ctx context.Context, userID, id, hash string) error {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activities SET import_pending_hash = NULL
		WHERE user_id = $1 AND id = $2 AND import_pending_hash = $3`, userID, id, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

// UpdateActivityFileInfoWithoutStoredFile records the original format and
// filename of an activity that has no stored original file. Activities with a
// file_id are left unchanged: their format and filename describe that stored
// file and must not be overwritten by data that was not stored.
func (db *DB) UpdateActivityFileInfoWithoutStoredFile(ctx context.Context, id, format, filename string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			original_file_format = $2,
			original_filename = $3
		WHERE id = $1 AND file_id IS NULL`,
		id, format, filename,
	)
	if err != nil {
		return fmt.Errorf("update file info: %w", err)
	}
	return nil
}

// LinkActivityOriginalFile points an activity at its stored original file and
// records that file's format and filename in the same statement, so the three
// columns are written together. An empty format or filename keeps the stored
// value.
func (db *DB) LinkActivityOriginalFile(ctx context.Context, id, fileID, format, filename string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			file_id = $2,
			original_file_format = COALESCE(NULLIF($3, ''), original_file_format),
			original_filename = COALESCE(NULLIF($4, ''), original_filename)
		WHERE id = $1`,
		id, fileID, format, filename,
	)
	if err != nil {
		return fmt.Errorf("link original file: %w", err)
	}
	return nil
}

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

// allowedSortColumns maps allowed sort_by parameter values to SQL column names.
var allowedSortColumns = map[string]string{
	"started_at":       "started_at",
	"distance_m":       "distance_m",
	"elevation_gain_m": "elevation_gain_m",
	"elapsed_time_s":   "elapsed_time_s",
}

// buildFilterSQL constructs dynamic WHERE conditions from ActivityFilters.
// startIdx is the first $N placeholder index to use for filter args. $1 is
// always the user id of the enclosing query.
// Returns the SQL fragment (e.g. "AND (sport_type = ANY($2)) AND (...)") and args slice.
func buildFilterSQL(filters model.ActivityFilters, startIdx int) (string, []any) {
	var conds []string
	var args []any
	idx := startIdx

	if len(filters.SportPredicates) > 0 {
		var parts []string
		for _, pred := range filters.SportPredicates {
			idx++
			sportIdx := idx
			args = append(args, pred.Sport)
			if pred.SubType == nil {
				parts = append(parts, fmt.Sprintf("sport_type = $%d", sportIdx))
				continue
			}
			idx++
			subIdx := idx
			args = append(args, *pred.SubType)
			parts = append(parts, fmt.Sprintf("(sport_type = $%d AND COALESCE(sub_type, '') = $%d)", sportIdx, subIdx))
		}
		if len(parts) > 0 {
			conds = append(conds, "("+strings.Join(parts, " OR ")+")")
		}
	} else if len(filters.SportTypes) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("sport_type = ANY($%d)", idx))
		args = append(args, filters.SportTypes)
	}
	if len(filters.SubTypes) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("sub_type = ANY($%d)", idx))
		args = append(args, filters.SubTypes)
	}
	// NOTE: (started_at AT TIME ZONE COALESCE(timezone, 'UTC'))::date cannot use
	// the (user_id, started_at) index because it's a non-deterministic expression
	// over two columns. This is acceptable for per-user queries (filtered by user_id
	// first). If performance becomes an issue with 10k+ activities, consider a
	// stored generated local_date column.
	if filters.DateFrom != "" {
		idx++
		conds = append(conds, fmt.Sprintf("(started_at AT TIME ZONE COALESCE(timezone, 'UTC'))::date >= $%d::date", idx))
		args = append(args, filters.DateFrom)
	}
	if filters.DateTo != "" {
		idx++
		conds = append(conds, fmt.Sprintf("(started_at AT TIME ZONE COALESCE(timezone, 'UTC'))::date <= $%d::date", idx))
		args = append(args, filters.DateTo)
	}
	if filters.IsIndoor != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_indoor = $%d", idx))
		args = append(args, *filters.IsIndoor)
	}
	if filters.IsElectric != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_electric = $%d", idx))
		args = append(args, *filters.IsElectric)
	}
	if filters.IsVirtual != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_virtual = $%d", idx))
		args = append(args, *filters.IsVirtual)
	}
	if filters.IsCommute != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_commute = $%d", idx))
		args = append(args, *filters.IsCommute)
	}
	if filters.HasGPS != nil {
		idx++
		conds = append(conds, fmt.Sprintf("has_gps = $%d", idx))
		args = append(args, *filters.HasGPS)
	}
	if filters.HasLocation != nil {
		if *filters.HasLocation {
			conds = append(conds, "location_lat IS NOT NULL AND location_lng IS NOT NULL")
		} else {
			conds = append(conds, "(location_lat IS NULL OR location_lng IS NULL)")
		}
	}
	if len(filters.CountryCodes) > 0 {
		if codes := normalizeCountryCodes(filters.CountryCodes); len(codes) > 0 {
			idx++
			conds = append(conds, fmt.Sprintf("visited_country_codes && $%d::text[]", idx))
			args = append(args, codes)
		}
	}
	if filters.GearID != "" {
		idx++
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM activity_gear_assignments aga"+
				" WHERE aga.activity_id = activities.id AND aga.gear_id = $%d::uuid AND aga.role_key = 'primary')",
			idx))
		args = append(args, filters.GearID)
	}
	if filters.Search != "" {
		idx++
		// The EXISTS subquery is self-contained (uses activities.id, not the outer rgm alias)
		// so it works in both the main list query and the COUNT query.
		conds = append(conds, fmt.Sprintf(`(
			title ILIKE '%%' || $%d || '%%'
			OR title_auto ILIKE '%%' || $%d || '%%'
			OR EXISTS (
				SELECT 1 FROM recording_group_members rgm_p
				JOIN recording_group_members rgm_s ON rgm_s.group_id = rgm_p.group_id
				JOIN activities a_s ON a_s.id = rgm_s.activity_id
				WHERE rgm_p.activity_id = activities.id
				  AND rgm_s.activity_id != activities.id
				  AND (a_s.title ILIKE '%%' || $%d || '%%' OR a_s.title_auto ILIKE '%%' || $%d || '%%')
			)
		)`, idx, idx, idx, idx))
		args = append(args, filters.Search)
	}
	if filters.LiftReview == "pending" {
		conds = append(conds, `EXISTS (
			SELECT 1
			FROM activity_lift_candidates alc
			WHERE alc.activity_id = activities.id
			  AND NOT alc.confirmed
			  AND NOT alc.rejected_by_user
		)`)
	}
	if filters.ValueReview == "open" {
		conds = append(conds, valueReviewOpenSQL("$1"))
	}
	if len(filters.IncludeTags) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("id IN (SELECT activity_id FROM activity_tags WHERE tag_id = ANY($%d))", idx))
		args = append(args, filters.IncludeTags)
	}
	if len(filters.ExcludeTags) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("id NOT IN (SELECT activity_id FROM activity_tags WHERE tag_id = ANY($%d))", idx))
		args = append(args, filters.ExcludeTags)
	}
	if len(filters.IncludeGear) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM activity_gear_assignments aga"+
				" WHERE aga.activity_id = activities.id AND aga.gear_id = ANY($%d::uuid[]) AND aga.role_key = 'primary')",
			idx))
		args = append(args, filters.IncludeGear)
	}
	if len(filters.ExcludeGear) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"NOT EXISTS (SELECT 1 FROM activity_gear_assignments aga"+
				" WHERE aga.activity_id = activities.id AND aga.gear_id = ANY($%d::uuid[]) AND aga.role_key = 'primary')",
			idx))
		args = append(args, filters.ExcludeGear)
	}
	if len(filters.IncludeDevices) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"(recording_device_id = ANY($%d) OR id IN ("+
				"SELECT activity_id FROM activity_sensors WHERE device_id = ANY($%d) "+
				"UNION "+
				"SELECT activity_id FROM activity_developer_apps WHERE device_id = ANY($%d)))",
			idx, idx, idx))
		args = append(args, filters.IncludeDevices)
	}
	if len(filters.ExcludeDevices) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"(recording_device_id IS NULL OR recording_device_id != ALL($%d)) "+
				"AND id NOT IN ("+
				"SELECT activity_id FROM activity_sensors WHERE device_id = ANY($%d) "+
				"UNION "+
				"SELECT activity_id FROM activity_developer_apps WHERE device_id = ANY($%d))",
			idx, idx, idx))
		args = append(args, filters.ExcludeDevices)
	}

	if len(conds) == 0 {
		return "", nil
	}
	// The fragment is spliced after the caller's user_id and visibility
	// predicates. Wrap every condition so a top-level OR inside one of them
	// can never escape that scope through operator precedence.
	return "AND (" + strings.Join(conds, ") AND (") + ")", args
}

func (db *DB) ListActivities(ctx context.Context, userID string, cursor string, limit int, sortBy string, sortDir string, filters model.ActivityFilters) (*model.ActivityList, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	// Validate sort parameters
	sqlCol, ok := allowedSortColumns[sortBy]
	if !ok {
		sortBy = "started_at"
		sqlCol = "started_at"
	}
	if sortDir != "asc" && sortDir != "desc" {
		sortDir = "desc"
	}

	// Determine comparison operator for cursor-based pagination.
	// DESC order: we want rows "less than" the cursor value → use <
	// ASC order: we want rows "greater than" the cursor value → use >
	cmpOp := "<"
	if sortDir == "asc" {
		cmpOp = ">"
	}

	// Parse cursor: base64(sortValue|id)
	// For started_at: sortValue is RFC3339Nano timestamp
	// For numeric columns: sortValue is the string representation of the number
	var cursorSortVal string
	var cursorID string
	hasCursor := false

	if cursor != "" {
		decoded, err := base64.URLEncoding.DecodeString(cursor)
		if err == nil {
			parts := strings.SplitN(string(decoded), "|", 2)
			if len(parts) == 2 {
				cursorSortVal = parts[0]
				cursorID = parts[1]
				hasCursor = true
			}
		}
	}

	var rows pgx.Rows
	var err error

	// Count with filters: $1 = userID, filter args start at $1
	countFilterSQL, countFilterArgs := buildFilterSQL(filters, 1)
	countArgs := []any{userID}
	countArgs = append(countArgs, countFilterArgs...)

	var total int
	if err := db.Pool.QueryRow(ctx,
		fmt.Sprintf(`SELECT COUNT(*) FROM activities WHERE user_id = $1 AND parent_id IS NULL AND NOT is_group_secondary AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id) %s`, countFilterSQL), countArgs...,
	).Scan(&total); err != nil {
		return nil, fmt.Errorf("count activities: %w", err)
	}

	activityTitleSQL := ActivityDisplayTitleSQL("activities")
	groupMemberTitleSQL := ActivityDisplayTitleSQL("a2")
	selectCols := `activities.id, sport_type, sub_type,
		COALESCE(
			NULLIF(` + activityTitleSQL + `, ''),
			(SELECT NULLIF(` + groupMemberTitleSQL + `, '')
			 FROM recording_group_members rgm2
			 JOIN activities a2 ON a2.id = rgm2.activity_id
			 WHERE rgm2.group_id = rgm.group_id
			   AND rgm2.activity_id != activities.id
			   AND (` + groupMemberTitleSQL + `) != ''
			 LIMIT 1)
		) AS title,
		activities.title_auto,
		COALESCE(activities.title_is_manual, false),
		started_at, distance_m,
		elapsed_time_s, elevation_gain_m, elevation_loss_m, is_indoor, is_electric, is_virtual, exclude_from_heatmap, exclude_from_stats, visibility,
		created_at, updated_at, sport_conflict_pending, timezone, rgm.group_id, visited_country_codes`

	// Build ORDER BY: primary sort column + tiebreaker id (same direction)
	orderClause := fmt.Sprintf("%s %s, id %s", sqlCol, strings.ToUpper(sortDir), strings.ToUpper(sortDir))

	// For nullable numeric columns, push NULLs to the end regardless of sort direction.
	// DESC → NULLS LAST (default for DESC, but be explicit)
	// ASC  → NULLS LAST (override default which is NULLS FIRST for ASC)
	if sqlCol != "started_at" {
		orderClause = fmt.Sprintf("%s %s NULLS LAST, id %s", sqlCol, strings.ToUpper(sortDir), strings.ToUpper(sortDir))
	}

	if hasCursor {
		if sortBy == "started_at" {
			// Parse cursor value as time
			cursorTime, parseErr := time.Parse(time.RFC3339Nano, cursorSortVal)
			if parseErr != nil {
				// Invalid cursor, fall through to no-cursor path
				hasCursor = false
			} else {
				// Base args: $1=userID, $2=cursorTime, $3=cursorID, then filters, then limit
				filterSQL, filterArgs := buildFilterSQL(filters, 3)
				allArgs := []any{userID, cursorTime, cursorID}
				allArgs = append(allArgs, filterArgs...)
				limitIdx := len(allArgs) + 1
				allArgs = append(allArgs, limit+1)

				query := fmt.Sprintf(`
					SELECT %s
					FROM activities
					LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
					WHERE user_id = $1
						AND parent_id IS NULL
						AND NOT is_group_secondary
						AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
						AND (%s, activities.id) %s ($2, $3)
						%s
					ORDER BY %s
					LIMIT $%d`, selectCols, sqlCol, cmpOp, filterSQL, orderClause, limitIdx)
				rows, err = db.Pool.Query(ctx, query, allArgs...)
			}
		} else if cursorSortVal == "" {
			// NULL cursor: the sort column was NULL for the last item.
			// Base args: $1=userID, $2=cursorID, then filters, then limit
			filterSQL, filterArgs := buildFilterSQL(filters, 2)
			allArgs := []any{userID, cursorID}
			allArgs = append(allArgs, filterArgs...)
			limitIdx := len(allArgs) + 1
			allArgs = append(allArgs, limit+1)

			query := fmt.Sprintf(`
				SELECT %s
				FROM activities
				LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
				WHERE user_id = $1
					AND parent_id IS NULL
					AND NOT is_group_secondary
					AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
					AND %s IS NULL
					AND activities.id %s $2
					%s
				ORDER BY %s
				LIMIT $%d`, selectCols, sqlCol, cmpOp, filterSQL, orderClause, limitIdx)
			rows, err = db.Pool.Query(ctx, query, allArgs...)
		} else {
			// Numeric column: parse as float64
			cursorNum, parseErr := strconv.ParseFloat(cursorSortVal, 64)
			if parseErr != nil {
				hasCursor = false
			} else {
				// Base args: $1=userID, $2=cursorNum, $3=cursorID, then filters, then limit
				filterSQL, filterArgs := buildFilterSQL(filters, 3)
				allArgs := []any{userID, cursorNum, cursorID}
				allArgs = append(allArgs, filterArgs...)
				limitIdx := len(allArgs) + 1
				allArgs = append(allArgs, limit+1)

				nullClause := fmt.Sprintf(`AND ((%s, activities.id) %s ($2, $3) OR %s IS NULL)`, sqlCol, cmpOp, sqlCol)
				query := fmt.Sprintf(`
					SELECT %s
					FROM activities
					LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
					WHERE user_id = $1
						AND parent_id IS NULL
						AND NOT is_group_secondary
						AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
						%s
						%s
					ORDER BY %s
					LIMIT $%d`, selectCols, nullClause, filterSQL, orderClause, limitIdx)
				rows, err = db.Pool.Query(ctx, query, allArgs...)
			}
		}
	}

	if !hasCursor {
		// Base args: $1=userID, then filters, then limit
		filterSQL, filterArgs := buildFilterSQL(filters, 1)
		allArgs := []any{userID}
		allArgs = append(allArgs, filterArgs...)
		limitIdx := len(allArgs) + 1
		allArgs = append(allArgs, limit+1)

		query := fmt.Sprintf(`
			SELECT %s
			FROM activities
			LEFT JOIN recording_group_members rgm ON rgm.activity_id = activities.id
			WHERE user_id = $1
			AND parent_id IS NULL
			AND NOT is_group_secondary
			AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships WHERE source_id = activities.id)
			%s
			ORDER BY %s
			LIMIT $%d`, selectCols, filterSQL, orderClause, limitIdx)
		rows, err = db.Pool.Query(ctx, query, allArgs...)
	}

	if err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}
	defer rows.Close()

	var activities []model.Activity
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID, &a.SportType, &a.SubType, &a.Title, &a.TitleAuto, &a.TitleIsManual, &a.StartedAt, &a.DistanceM,
			&a.ElapsedTimeS, &a.ElevationGainM, &a.ElevationLossM, &a.IsIndoor, &a.IsElectric, &a.IsVirtual, &a.ExcludeFromHeatmap, &a.ExcludeFromStats, &a.Visibility,
			&a.CreatedAt, &a.UpdatedAt, &a.SportConflictPending, &a.Timezone, &a.RecordingGroupID, &a.VisitedCountryCodes,
		); err != nil {
			return nil, fmt.Errorf("scan activity: %w", err)
		}
		a.Tags = []string{}
		a.NeedsClassification = a.SportType == "unknown"
		activities = append(activities, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activities: %w", err)
	}

	result := &model.ActivityList{
		Activities: activities,
		Total:      total,
	}
	// Account-wide, so the first page carries it; a follow-up page (with
	// a cursor) does not count again.
	if filters.ValueReview == "open" && cursor == "" {
		n, err := db.CountValueBulkActivities(ctx, ValueBulkSelection{
			UserID:  userID,
			Action:  ValueBulkAcknowledge,
			Metrics: valueMetrics,
		})
		if err != nil {
			return nil, err
		}
		result.ValueReviewOpenAuto = &n
	}

	if len(activities) > limit {
		result.Activities = activities[:limit]
		last := activities[limit-1]

		// Build cursor value based on sort column
		var sortVal string
		switch sortBy {
		case "started_at":
			sortVal = last.StartedAt.Format(time.RFC3339Nano)
		case "distance_m":
			if last.DistanceM != nil {
				sortVal = strconv.FormatFloat(*last.DistanceM, 'f', -1, 64)
			} else {
				sortVal = ""
			}
		case "elevation_gain_m":
			if last.ElevationGainM != nil {
				sortVal = strconv.FormatFloat(*last.ElevationGainM, 'f', -1, 64)
			} else {
				sortVal = ""
			}
		case "elapsed_time_s":
			if last.ElapsedTimeS != nil {
				sortVal = strconv.Itoa(*last.ElapsedTimeS)
			} else {
				sortVal = ""
			}
		}

		cursorStr := sortVal + "|" + last.ID
		result.NextCursor = base64.URLEncoding.EncodeToString([]byte(cursorStr))
	}

	if result.Activities == nil {
		result.Activities = []model.Activity{}
	}

	return result, nil
}

func (db *DB) UpdateActivity(ctx context.Context, id, userID string, update *model.ActivityUpdate) (*model.Activity, error) {
	_, after, err := db.UpdateActivityWithSnapshot(ctx, id, userID, update)
	return after, err
}

// UpdateActivityWithSnapshot takes the before image under the same row lock
// as the edit. A competing edit may have committed between request admission
// and this write, even if the request restores the original values.
func (db *DB) UpdateActivityWithSnapshot(ctx context.Context, id, userID string, update *model.ActivityUpdate) (*model.Activity, *model.Activity, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("update activity: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, nil, fmt.Errorf("update activity: %w", err)
	}
	var parsedSportType, parsedSubType *string
	err = tx.QueryRow(ctx, `SELECT parsed_sport_type, parsed_sub_type FROM activities
		WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, id, userID).Scan(&parsedSportType, &parsedSubType)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update activity: lock activity: %w", err)
	}
	before, err := getActivity(ctx, tx, id)
	if err != nil {
		return nil, nil, err
	}
	if before == nil {
		return nil, nil, ErrNotFound
	}
	after, err := db.updateLockedActivity(ctx, tx, before, update, parsedSportType, parsedSubType)
	return before, after, err
}

func (db *DB) updateLockedActivity(ctx context.Context, tx pgx.Tx, before *model.Activity, update *model.ActivityUpdate, parsedSportType, parsedSubType *string) (*model.Activity, error) {
	id, userID := before.ID, before.UserID
	b := newSetBuilder(3)
	clearSportConflict := update.SportType != nil || update.SubType != nil ||
		update.IsIndoor != nil || update.IsElectric != nil || update.IsVirtual != nil

	if update.ClearTitle != nil && *update.ClearTitle {
		b.SetExpr("title = NULL")
		b.SetExpr("title_is_manual = false")
	} else if update.Title != nil {
		b.Set("title", *update.Title)
		b.SetExpr("title_is_manual = true")
	}
	if update.ClearDescription != nil && *update.ClearDescription {
		b.SetExpr("description = NULL")
	} else if update.Description != nil {
		b.Set("description", *update.Description)
	}
	if update.SportType != nil || update.SubType != nil {
		rawSportType := before.SportType
		if update.SportType != nil {
			rawSportType = *update.SportType
		}
		rawSubType := derefOr(before.SubType, "")
		if update.SubType != nil {
			rawSubType = *update.SubType
		}
		tuple, patch, err := sport.NormalizeSelectableSportTuple(rawSportType, rawSubType)
		if err != nil {
			return nil, err
		}
		b.Set("sport_type", tuple.SportType)
		if tuple.SubType == "" {
			b.SetExpr("sub_type = NULL")
		} else {
			b.Set("sub_type", tuple.SubType)
		}
		if patch.IsElectric != nil {
			update.IsElectric = patch.IsElectric
		}
		if patch.IsIndoor != nil {
			update.IsIndoor = patch.IsIndoor
		} else if sport.IsIndoor(tuple.SportType, tuple.SubType) {
			v := true
			update.IsIndoor = &v
		}

		// Determine if the effective values differ from parsed values.
		parsedST := derefOr(parsedSportType, "")
		parsedSub := derefOr(parsedSubType, "")
		isManual := tuple.SportType != parsedST || tuple.SubType != parsedSub
		b.SetExpr(fmt.Sprintf("sport_type_is_manual = %t", isManual))
	}
	if update.IsIndoor != nil {
		b.Set("is_indoor", *update.IsIndoor)
	}
	if update.IsElectric != nil {
		b.Set("is_electric", *update.IsElectric)
	}
	if update.IsVirtual != nil {
		b.Set("is_virtual", *update.IsVirtual)
		if *update.IsVirtual {
			b.Set("exclude_from_heatmap", true)
		} else if update.ExcludeFromHeatmap == nil {
			b.Set("exclude_from_heatmap", false)
		}
	}
	if update.Visibility != nil {
		b.Set("visibility", *update.Visibility)
	}
	if update.HideMap != nil {
		b.Set("hide_map", *update.HideMap)
	}
	if update.DataVisibility != nil {
		b.Set("data_visibility", update.DataVisibility)
	}
	// gear_id is no longer a column on activities; it is derived from
	// activity_gear_assignments (primary role). We capture the desired state
	// here and apply it after the activities UPDATE finishes.
	var (
		clearPrimaryGear bool
		setPrimaryGearID string
	)
	if update.GearID != nil {
		if string(update.GearID) == "null" {
			clearPrimaryGear = true
		} else {
			var gearID string
			if err := json.Unmarshal(update.GearID, &gearID); err == nil && gearID != "" {
				setPrimaryGearID = gearID
			} else if err == nil {
				// Empty string explicitly sent → treat as clear.
				clearPrimaryGear = true
			}
		}
	}
	if update.LocationLat != nil {
		b.Set("location_lat", *update.LocationLat)
	}
	if update.LocationLng != nil {
		b.Set("location_lng", *update.LocationLng)
	}
	if update.ExcludeLiftSubtraction != nil {
		b.Set("exclude_lift_subtraction", *update.ExcludeLiftSubtraction)
	}
	if update.ClearWorkoutFeel != nil && *update.ClearWorkoutFeel {
		b.SetExpr("workout_feel = NULL")
	} else if update.WorkoutFeel != nil {
		b.Set("workout_feel", *update.WorkoutFeel)
	}
	if update.ClearWorkoutRpe != nil && *update.ClearWorkoutRpe {
		b.SetExpr("workout_rpe = NULL")
	} else if update.WorkoutRpe != nil {
		b.Set("workout_rpe", *update.WorkoutRpe)
	}
	if update.ExcludeFromHeatmap != nil {
		skipExplicitHeatmap := false
		if update.IsVirtual != nil && *update.IsVirtual {
			if !*update.ExcludeFromHeatmap {
				return nil, ErrVirtualHeatmapRequired
			}
			skipExplicitHeatmap = true
		}
		if !skipExplicitHeatmap && !*update.ExcludeFromHeatmap {
			effectiveVirtual := before.IsVirtual
			if update.IsVirtual != nil {
				effectiveVirtual = *update.IsVirtual
			}
			if effectiveVirtual {
				return nil, ErrVirtualHeatmapRequired
			}
		}
		if !skipExplicitHeatmap {
			b.Set("exclude_from_heatmap", *update.ExcludeFromHeatmap)
		}
	}
	if update.ExcludeFromStats != nil {
		b.Set("exclude_from_stats", *update.ExcludeFromStats)
	}
	if clearSportConflict {
		b.Set("sport_conflict_pending", false)
	}

	var recheckUsers []string
	if b.HasSets() || update.Tags != nil {
		var err error
		recheckUsers, err = updateActivityColumnsWithTags(ctx, tx, id, userID, b, update.Tags, before.Tags)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("update activity: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	if clearSportConflict {
		if err := db.ResolveImportQueueByActivity(ctx, userID, id); err != nil {
			slog.Warn("update activity: failed to resolve sport conflict queue", "activity_id", id, "user_id", userID, "error", err)
		}
	}

	// RETURNING captures the displaced item in the statement that changes it.
	if clearPrimaryGear || setPrimaryGearID != "" {
		var impacted []string
		if clearPrimaryGear {
			var oldID string
			// The deletion trigger handles existing assignments. An explicit
			// clear also confirms absence when a restore left no row to delete.
			err := db.Pool.QueryRow(ctx, `
				WITH removed AS (
				    DELETE FROM activity_gear_assignments
				    WHERE activity_id=$1 AND user_id=$2 AND role_key='primary'
				    RETURNING gear_id
				), confirmed_empty AS (
				    UPDATE activities SET rule_unavailable_sources=array_remove(rule_unavailable_sources,'gear')
				    WHERE id=$1 AND user_id=$2 AND 'gear'=ANY(rule_unavailable_sources)
				      AND NOT EXISTS (SELECT FROM removed)
				)
				SELECT COALESCE((SELECT gear_id::text FROM removed),'')
				FROM activities WHERE id=$1 AND user_id=$2`, id, userID).Scan(&oldID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrNotFound
			}
			if err != nil {
				return nil, fmt.Errorf("update activity: clear gear: %w", err)
			}
			if oldID != "" {
				impacted = []string{oldID}
			}
		} else {
			var err error
			impacted, err = SetUserPrimaryGearTx(ctx, db.Pool, userID, setPrimaryGearID, []string{id})
			if err != nil {
				return nil, fmt.Errorf("update activity: assign gear: %w", err)
			}
		}
		if err := db.RefreshDirectGearUsage(ctx, userID, impacted); err != nil {
			return nil, fmt.Errorf("update activity: refresh assigned gear: %w", err)
		}
	}
	if update.ExcludeLiftSubtraction != nil {
		if _, err := db.RefreshGearUsageForActivityMetricChange(ctx, id, userID); err != nil {
			return nil, fmt.Errorf("update activity: refresh gear usage: %w", err)
		}
	}

	return db.GetActivity(ctx, id)
}

// updateActivityColumnsWithTags writes the columns of b and, when newTags is
// non-nil, resolves desired tags under the unified lock hierarchy
// (lifecycle -> activities -> tags complete set) so both activities.tags and
// non-modifier activity_tags (plus atomic activity_tag_removals) derive from
// the same canonical owned-tag identity set, while preserving unresolved legacy
// tag names that were already on the activity until explicitly removed/repaired.
// Modifier tags are kept in sync by the activities BEFORE+AFTER triggers.
func updateActivityColumnsWithTags(ctx context.Context, tx pgx.Tx, id, userID string, b *setBuilder, newTags, currentTags []string) ([]string, error) {
	return watchValueCheckInputsTx(ctx, tx, id, userID, func() error {
		type lockedTag struct {
			id            string
			name          string
			isSystem      bool
			systemCode    string
			hasAutomation bool
		}
		var (
			lockedByID            map[string]lockedTag
			desiredNonModifierIDs map[string]struct{}
		)
		if newTags != nil {
			requested := make([]string, 0, len(newTags))
			seenReq := make(map[string]struct{}, len(newTags))
			for _, n := range newTags {
				if n == "" {
					continue
				}
				if _, dup := seenReq[n]; dup {
					continue
				}
				seenReq[n] = struct{}{}
				requested = append(requested, n)
			}

			existingRawTags := make(map[string]struct{}, len(currentTags))
			for _, cur := range currentTags {
				if cur != "" {
					existingRawTags[cur] = struct{}{}
				}
			}

			// Level 3: lock all relevant user tags (requested, currently linked,
			// and all 4 modifier system tags) in one deterministic PK-ordered query.
			rows, err := tx.Query(ctx, `
				SELECT id::text, name, is_system, COALESCE(system_code, ''), has_automation
				FROM tags
				WHERE user_id = $1
				  AND (
				      name = ANY($2::text[])
				      OR id IN (SELECT tag_id FROM activity_tags WHERE activity_id = $3)
				      OR (is_system IS TRUE AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))
				  )
				ORDER BY id
				FOR NO KEY UPDATE`,
				userID, requested, id,
			)
			if err != nil {
				return fmt.Errorf("update activity: lock tags: %w", err)
			}
			lockedByID = make(map[string]lockedTag)
			lockedByName := make(map[string]lockedTag)
			for rows.Next() {
				var lt lockedTag
				if err := rows.Scan(&lt.id, &lt.name, &lt.isSystem, &lt.systemCode, &lt.hasAutomation); err != nil {
					rows.Close()
					return fmt.Errorf("update activity: scan locked tag: %w", err)
				}
				lockedByID[lt.id] = lt
				lockedByName[lt.name] = lt
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("update activity: iterate locked tags: %w", err)
			}

			// Derive canonical activities.tags and non-modifier target IDs from
			// validated owned tags. Preserve unresolved legacy tag names that were
			// already on the activity until explicitly removed/repaired, while still
			// rejecting brand-new unknown raw tag names.
			canonicalNames := make([]string, 0, len(requested))
			desiredNonModifierIDs = make(map[string]struct{}, len(requested))
			for _, reqName := range requested {
				if lt, ok := lockedByName[reqName]; ok {
					canonicalNames = append(canonicalNames, lt.name)
					if !lt.isSystem || !IsSystemModifierCode(lt.systemCode) {
						desiredNonModifierIDs[lt.id] = struct{}{}
					}
					continue
				}
				if _, wasPresent := existingRawTags[reqName]; wasPresent {
					canonicalNames = append(canonicalNames, reqName)
				}
			}
			b.Set("tags", canonicalNames)
		}

		if b.HasSets() {
			args := append([]any{id, userID}, b.Args()...)
			if _, err := tx.Exec(ctx,
				fmt.Sprintf(`UPDATE activities SET %s WHERE id = $1 AND user_id = $2`, b.Clause()),
				args...); err != nil {
				return fmt.Errorf("update activity: %w", err)
			}
		}

		if newTags != nil {
			// Load existing non-modifier activity_tags rows for this activity.
			existingRows, err := tx.Query(ctx, `
				SELECT atg.tag_id::text, atg.assigned_by
				FROM activity_tags atg
				JOIN tags t ON t.id = atg.tag_id AND t.user_id = $2
				WHERE atg.activity_id = $1
				  AND NOT (t.is_system IS TRUE AND COALESCE(t.system_code, '') IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))`,
				id, userID,
			)
			if err != nil {
				return fmt.Errorf("update activity: list existing activity_tags: %w", err)
			}
			existingIDs := make(map[string]struct{})
			var toRemove []string
			for existingRows.Next() {
				var tagID, assignedBy string
				if err := existingRows.Scan(&tagID, &assignedBy); err != nil {
					existingRows.Close()
					return fmt.Errorf("update activity: scan existing activity_tag: %w", err)
				}
				existingIDs[tagID] = struct{}{}
				if _, keep := desiredNonModifierIDs[tagID]; !keep {
					toRemove = append(toRemove, tagID)
				}
			}
			if err := existingRows.Err(); err != nil {
				return fmt.Errorf("update activity: iterate existing activity_tags: %w", err)
			}

			// Remove links no longer present, recording activity_tag_removals atomically
			// using the live locked tag metadata.
			for _, tagID := range toRemove {
				var assignedBy string
				delErr := tx.QueryRow(ctx,
					`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2 RETURNING assigned_by`,
					id, tagID,
				).Scan(&assignedBy)
				if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
					return fmt.Errorf("update activity: delete activity_tag: %w", delErr)
				}
				lt := lockedByID[tagID]
				if delErr == nil && shouldRecordTagRemoval(lt.isSystem, lt.hasAutomation, assignedBy) {
					if _, err := tx.Exec(ctx,
						`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
						id, tagID); err != nil {
						return fmt.Errorf("update activity: record tag removal: %w", err)
					}
				}
			}

			// Add links for newly added non-modifier owned tags and clear any prior removal record.
			for tagID := range desiredNonModifierIDs {
				if _, had := existingIDs[tagID]; had {
					continue
				}
				if err := linkActivityTagNoCountExec(ctx, tx, id, tagID, "manual"); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx,
					`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
					id, tagID); err != nil {
					return fmt.Errorf("update activity: clear tag removal: %w", err)
				}
			}
		}
		return nil
	})
}

// updateActivityColumnsTx writes the columns of b to the user's activity in
// tx. When the update changes a check input of the governed totals (see
// valueCheckInputColumns), a re-check of the activity is queued in tx. It
// returns the users to pass to StartQueuedRecompute after the commit (none
// when nothing was queued or the user has no such activity).
func updateActivityColumnsTx(ctx context.Context, tx pgx.Tx, id, userID string, b *setBuilder) ([]string, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("update activity: %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT true FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
		id, userID,
	).Scan(&exists); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("update activity: lock activity: %w", err)
	}
	args := append([]any{id, userID}, b.Args()...)
	users, err := watchValueCheckInputsTx(ctx, tx, id, userID, func() error {
		_, err := tx.Exec(ctx,
			fmt.Sprintf(`UPDATE activities SET %s WHERE id = $1 AND user_id = $2`, b.Clause()),
			args...)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update activity: %w", err)
	}
	return users, nil
}

func (db *DB) UpdateActivityMetadataTx(ctx context.Context, tx pgx.Tx, id, userID string, update *model.ActivityUpdate) (*model.Activity, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("update activity metadata: %w", err)
	}
	b := newSetBuilder(3)
	clearSportConflict := update.SportType != nil || update.SubType != nil

	if update.Title != nil {
		b.Set("title", *update.Title)
		b.SetExpr("title_is_manual = true")
	}
	if update.Description != nil {
		b.Set("description", *update.Description)
	}
	if update.SportType != nil || update.SubType != nil {
		var currentSportType string
		var currentSubType, parsedSportType, parsedSubType *string
		_ = tx.QueryRow(ctx,
			`SELECT sport_type, sub_type, parsed_sport_type, parsed_sub_type FROM activities WHERE id = $1 AND user_id = $2`,
			id, userID,
		).Scan(&currentSportType, &currentSubType, &parsedSportType, &parsedSubType)

		rawSportType := currentSportType
		if update.SportType != nil {
			rawSportType = *update.SportType
		}
		rawSubType := derefOr(currentSubType, "")
		if update.SubType != nil {
			rawSubType = *update.SubType
		}
		tuple, patch, err := sport.NormalizeSelectableSportTuple(rawSportType, rawSubType)
		if err != nil {
			return nil, err
		}
		b.Set("sport_type", tuple.SportType)
		if tuple.SubType == "" {
			b.SetExpr("sub_type = NULL")
		} else {
			b.Set("sub_type", tuple.SubType)
		}
		if patch.IsElectric != nil {
			b.Set("is_electric", *patch.IsElectric)
		}
		if patch.IsIndoor != nil {
			b.Set("is_indoor", *patch.IsIndoor)
		} else if sport.IsIndoor(tuple.SportType, tuple.SubType) {
			b.Set("is_indoor", true)
		}
		parsedST := derefOr(parsedSportType, "")
		parsedSub := derefOr(parsedSubType, "")
		b.SetExpr(fmt.Sprintf("sport_type_is_manual = %t", tuple.SportType != parsedST || tuple.SubType != parsedSub))
	}
	if clearSportConflict {
		b.Set("sport_conflict_pending", false)
	}
	if b.HasSets() {
		// A changed sport tuple queues a re-check of the totals in tx; the
		// caller calls StartQueuedRecompute after the commit.
		if _, err := updateActivityColumnsTx(ctx, tx, id, userID, b); err != nil {
			return nil, fmt.Errorf("update activity metadata: %w", err)
		}
	}
	var a model.Activity
	if err := tx.QueryRow(ctx,
		`SELECT id::text, user_id::text, title, description, sport_type, sub_type
		   FROM activities WHERE id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&a.ID, &a.UserID, &a.Title, &a.Description, &a.SportType, &a.SubType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrActivityNotFound
		}
		return nil, fmt.Errorf("update activity metadata: reload: %w", err)
	}
	return &a, nil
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

type dbQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// withOptionalSavepoint isolates best-effort metadata lookups in a PostgreSQL
// SAVEPOINT when q is a pgx.Tx so a permission/missing-schema failure cannot
// leave the enclosing transaction in an aborted state (SQLSTATE 25P02).
// Context cancellation and unexpected DB errors are propagated to the caller.
func withOptionalSavepoint(ctx context.Context, q dbQueryer, fn func(dbQueryer) error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	var runErr error
	if tx, ok := q.(pgx.Tx); ok {
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := fn(sp); err != nil {
			_ = sp.Rollback(ctx)
			runErr = err
		} else {
			return sp.Commit(ctx)
		}
	} else {
		runErr = fn(q)
	}
	if runErr == nil || errors.Is(runErr, pgx.ErrNoRows) {
		return nil
	}
	if isOptionalMetadataIgnorableErr(runErr) {
		return nil
	}
	return runErr
}

func isOptionalMetadataIgnorableErr(err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code {
		case "42501", // insufficient_privilege
			"42P01", // undefined_table
			"42703": // undefined_column
			return true
		}
	}
	return false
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

// ListActivityIDsForUser returns all activity IDs belonging to the given user.
func (db *DB) ListActivityIDsForUser(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM activities WHERE user_id = $1 ORDER BY started_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list activity ids: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity ids: %w", err)
	}
	return ids, nil
}

// UpdateRunningForm publishes a computation only while the activity is still
// running. A nil tier denotes cleanup after leaving running. Check both cases
// in the UPDATE so an older worker cannot undo a newer sport change.
func (db *DB) UpdateRunningForm(ctx context.Context, activityID string, dutyFactor, verticalRatio, gctAsymmetry, fatigueDuty, fatigueVR *float64, tier *int) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			running_form_duty_factor = $2,
			running_form_vertical_ratio = $3,
			running_form_gct_asymmetry_pct = $4,
			running_form_fatigue_duty = $5,
			running_form_fatigue_vr = $6,
			running_form_tier = $7
		WHERE id = $1 AND (sport_type = 'running') = $8`,
		activityID, dutyFactor, verticalRatio, gctAsymmetry, fatigueDuty, fatigueVR, tier, tier != nil)
	return err
}

// ReprocessOriginal identifies the bytes and session resolved before parsing.
// A shared recording keeps its file ID separate from the child's own file ID.
type ReprocessOriginal struct {
	FileID, FileHash                       string
	ParentID, ParentFileID, ParentFileHash string
}

// ReprocessInfo holds the data needed to reprocess an activity from its original file.
type ReprocessInfo struct {
	FileFormat        string
	SportTypeIsManual bool
	OriginalFilename  string
	ReprocessOriginal
	ParentFilename    string
	ImportPending     bool
	TotalsUnavailable bool   `json:"-"`
	UserID            string // activity owner

	// Stored sport state. A re-parse whose file carries no sport keeps it
	// instead of resetting the activity to the unknown sport.
	SportType       string
	SubType         string
	ParsedSportType string
	ParsedSubType   string
	IsElectric      bool
	IsIndoor        bool
	IsVirtual       bool
	IsCommute       bool
}

// GetActivityReprocessInfo loads the fields needed to re-parse an activity from S3 or ShadowFS.
func (db *DB) GetActivityReprocessInfo(ctx context.Context, activityID string) (*ReprocessInfo, error) {
	var info ReprocessInfo
	err := db.Pool.QueryRow(ctx,
		`SELECT COALESCE(a.original_file_format, ''), COALESCE(a.sport_type_is_manual, false), COALESCE(a.original_filename, ''),
		        COALESCE(a.file_id::text, ''), COALESCE(a.file_hash, ''), a.user_id,
		        COALESCE(p.id::text, ''), COALESCE(p.file_id::text, ''), COALESCE(p.file_hash, ''), COALESCE(p.original_filename, ''),
		        a.import_pending_hash IS NOT NULL OR p.import_pending_hash IS NOT NULL,
                'totals'=ANY(a.rule_unavailable_sources),
		        COALESCE(a.sport_type, ''), COALESCE(a.sub_type, ''),
		        COALESCE(a.parsed_sport_type, ''), COALESCE(a.parsed_sub_type, ''),
		        COALESCE(a.is_electric, false), COALESCE(a.is_indoor, false), COALESCE(a.is_virtual, false),
		        COALESCE(a.is_commute, false)
		 FROM activities a
		 LEFT JOIN activities p ON p.id = a.parent_id AND p.user_id = a.user_id AND p.sport_type = 'multisport'
		     AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = a.id)
		 WHERE a.id = $1`,
		activityID,
	).Scan(&info.FileFormat, &info.SportTypeIsManual, &info.OriginalFilename, &info.FileID, &info.FileHash, &info.UserID,
		&info.ParentID, &info.ParentFileID, &info.ParentFileHash, &info.ParentFilename, &info.ImportPending, &info.TotalsUnavailable,
		&info.SportType, &info.SubType,
		&info.ParsedSportType, &info.ParsedSubType,
		&info.IsElectric, &info.IsIndoor, &info.IsVirtual, &info.IsCommute)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get reprocess info: %w", err)
	}
	return &info, nil
}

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

// ReprocessFilter defines optional filters for batch reprocessing.
type ReprocessFilter struct {
	SportTypes []string   `json:"sport_types,omitempty"`
	Format     string     `json:"format,omitempty"`
	Before     *time.Time `json:"before,omitempty"`
	After      *time.Time `json:"after,omitempty"`
	IDs        []string   `json:"ids,omitempty"`
	Scope      []string   `json:"scope,omitempty"` // streams, sensors, metrics, sport_type
	// BBox restricts the match to activities whose track (or start point when
	// the activity has no track geometry) overlaps any [minLon, minLat,
	// maxLon, maxLat] box. It also applies together with IDs.
	BBox [][4]float64 `json:"bbox,omitempty"`
}

// bboxActivityClause returns a WHERE fragment matching activities that overlap
// any of the boxes, with placeholders numbered from argIdx (four per box), and
// the matching arguments. The bounding-box test `&&` uses the GiST index on
// track_full; activities without track geometry fall back to start_location.
// More than maxBBoxFilterBoxes boxes are first merged into that many
// (boundBBoxes): the clause then matches a superset, never fewer activities.
func bboxActivityClause(boxes [][4]float64, argIdx int) (string, []any) {
	boxes = boundBBoxes(boxes, maxBBoxFilterBoxes)
	parts := make([]string, 0, len(boxes))
	args := make([]any, 0, len(boxes)*4)
	for _, b := range boxes {
		env := fmt.Sprintf("ST_MakeEnvelope($%d, $%d, $%d, $%d, 4326)", argIdx, argIdx+1, argIdx+2, argIdx+3)
		argIdx += 4
		args = append(args, b[0], b[1], b[2], b[3])
		parts = append(parts, fmt.Sprintf(
			`(EXISTS (SELECT 1 FROM activity_tracks t WHERE t.activity_id = activities.id AND t.track_full IS NOT NULL AND t.track_full && %[1]s)
			  OR (NOT EXISTS (SELECT 1 FROM activity_tracks t WHERE t.activity_id = activities.id AND t.track_full IS NOT NULL)
			      AND activities.start_location && %[1]s))`, env))
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// ListActivityIDsFiltered returns activity IDs matching the given filter criteria.
func (db *DB) ListActivityIDsFiltered(ctx context.Context, userID string, filter *ReprocessFilter) ([]string, error) {
	if filter == nil {
		return db.ListActivityIDsForUser(ctx, userID)
	}

	// If explicit IDs are given, use only those (scoped to user).
	if len(filter.IDs) > 0 {
		idQuery := `SELECT id FROM activities WHERE user_id = $1 AND id = ANY($2)`
		idArgs := []any{userID, filter.IDs}
		if len(filter.BBox) > 0 {
			clause, bboxArgs := bboxActivityClause(filter.BBox, 3)
			idQuery += " AND " + clause
			idArgs = append(idArgs, bboxArgs...)
		}
		rows, err := db.Pool.Query(ctx, idQuery+` ORDER BY started_at DESC`, idArgs...)
		if err != nil {
			return nil, fmt.Errorf("list filtered ids: %w", err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, fmt.Errorf("scan id: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("list filtered ids: %w", err)
		}
		return ids, nil
	}

	// Build dynamic WHERE clause.
	where := []string{"user_id = $1"}
	args := []any{userID}
	argIdx := 2

	if len(filter.SportTypes) > 0 {
		where = append(where, fmt.Sprintf("sport_type = ANY($%d)", argIdx))
		args = append(args, filter.SportTypes)
		argIdx++
	}
	if filter.Format != "" {
		where = append(where, fmt.Sprintf("original_file_format = $%d", argIdx))
		args = append(args, filter.Format)
		argIdx++
	}
	if filter.Before != nil {
		where = append(where, fmt.Sprintf("started_at < $%d", argIdx))
		args = append(args, *filter.Before)
		argIdx++
	}
	if filter.After != nil {
		where = append(where, fmt.Sprintf("started_at >= $%d", argIdx))
		args = append(args, *filter.After)
		argIdx++
	}
	if len(filter.BBox) > 0 {
		clause, bboxArgs := bboxActivityClause(filter.BBox, argIdx)
		where = append(where, clause)
		args = append(args, bboxArgs...)
	}

	query := fmt.Sprintf(
		`SELECT id FROM activities WHERE %s ORDER BY started_at DESC`,
		strings.Join(where, " AND "),
	)

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list filtered ids: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list filtered ids: %w", err)
	}
	return ids, nil
}

// FindActivitiesByTimeRange findet Aktivitäten in einem Zeitfenster mit passendem Sport.
// Wird für Tier-1 GPS-Identity-Matching im DuplicateDetector verwendet.
// Sport-Filter wird nur angewendet wenn sportType bekannt ist (nicht "unknown"/"generic"/leer),
// damit plattformübergreifende Duplikate erkannt werden (z.B. Garmin "cycling" vs Komoot "unknown").
// Include grouped and multisport legs so standalone exports can match
// their own source. Prefer the closest start time among simultaneous rides.
func (db *DB) FindActivitiesByTimeRange(ctx context.Context, userID string, from, to time.Time, sportType string) ([]model.Activity, error) {
	knownSport := sportType != "" && sportType != "unknown" && sportType != "generic"

	query := `SELECT id, parent_id, sport_type, started_at, elapsed_time_s, distance_m,
	                 avg_heart_rate, max_heart_rate, avg_power_w, max_power_w,
	                 avg_cadence, avg_temperature_c, elevation_gain_m
	          FROM activities
	          WHERE user_id = $1 AND started_at BETWEEN $2 AND $3`
	args := []any{userID, from, to, from.Add(to.Sub(from) / 2)}
	if knownSport {
		query += " AND sport_type = $5"
		args = append(args, sportType)
	}
	query += " ORDER BY abs(extract(epoch FROM started_at - $4::timestamptz)), id LIMIT 6"

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []model.Activity
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID, &a.ParentID, &a.SportType, &a.StartedAt, &a.ElapsedTimeS, &a.DistanceM,
			&a.AvgHeartRate, &a.MaxHeartRate, &a.AvgPowerW, &a.MaxPowerW,
			&a.AvgCadence, &a.AvgTemperatureC, &a.ElevationGainM,
		); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// GetImportSettings lädt die Import-Einstellungen eines Nutzers.
// Bei Fehler oder fehlenden Einstellungen: sichere Defaults zurückgeben.
func (db *DB) GetImportSettings(ctx context.Context, userID string) (*model.ImportSettings, error) {
	var s model.ImportSettings
	err := db.Pool.QueryRow(ctx,
		`SELECT COALESCE(import_conflict_strategy, 'enrich_missing'),
		        COALESCE(gps_duplicate_threshold, 75),
		        COALESCE(fusion_time_window_min, 30)
		 FROM users WHERE id = $1`, userID,
	).Scan(&s.ConflictStrategy, &s.GPSDuplicateThreshold, &s.FusionTimeWindowMin)
	if err != nil {
		return &model.ImportSettings{ConflictStrategy: "enrich_missing", GPSDuplicateThreshold: 75, FusionTimeWindowMin: 30}, nil
	}
	return &s, nil
}

// UpdateImportSettings speichert die Import-Einstellungen eines Nutzers.
func (db *DB) UpdateImportSettings(ctx context.Context, userID string, s *model.ImportSettings) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET import_conflict_strategy = $2, gps_duplicate_threshold = $3, fusion_time_window_min = $4 WHERE id = $1`,
		userID, s.ConflictStrategy, s.GPSDuplicateThreshold, s.FusionTimeWindowMin,
	)
	return err
}

// suppress unused import warning — pgxpool is used transitively via db.Pool
var _ = (*pgxpool.Pool)(nil)
