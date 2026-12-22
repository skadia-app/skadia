package database

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// streamCopier is the COPY capability shared by *pgxpool.Pool and pgx.Tx.
type streamCopier interface {
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

// InsertStreams writes stream points for an activity. Every column written
// here must also be read by GetStreamPoints, so stream rewrites (ReplaceStreams)
// keep all data.
//
// The copy and the streams_rev bump share one transaction.
func (db *DB) InsertStreams(ctx context.Context, activityID string, streams []model.StreamPoint) error {
	if len(streams) == 0 {
		return nil
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin stream insert: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := db.InsertStreamsTx(ctx, tx, activityID, streams); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit stream insert: %w", err)
	}
	return nil
}

// InsertStreamsTx is InsertStreams within a caller-managed transaction.
func (db *DB) InsertStreamsTx(ctx context.Context, tx pgx.Tx, activityID string, streams []model.StreamPoint) error {
	if len(streams) == 0 {
		return nil
	}
	if err := copyStreams(ctx, tx, activityID, streams); err != nil {
		return err
	}
	// copyStreams stores a subset of these times (it may consolidate rows),
	// so their span bounds the rows written.
	lo, hi := streamTimeSpan(streams, func(p *model.StreamPoint) time.Time { return p.Time })
	return bumpStreamsRevWidenTx(ctx, tx, activityID, lo, hi)
}

func copyStreams(ctx context.Context, q streamCopier, activityID string, streams []model.StreamPoint) error {
	if len(streams) == 0 {
		return nil
	}

	// Fast-path: when input is already strictly monotonic with zero duplicate
	// timestamps, skip consolidation completely to avoid transient allocations
	// on clean streams.
	if !activityutil.IsStrictlyMonotonicUnique(streams) {
		// Defensive lossless-only consolidation guard: normalize exact duplicates
		// and complementary NULL/non-NULL splits, while NEVER silently resolving
		// genuine non-nil timestamp conflicts (so DB-to-DB rewriters like DEM
		// correction preserve conflicting rows untouched). When the input contains
		// a backward clock jump, consolidate per monotonic run so samples separated
		// by a device clock reset are never fused across runs.
		var res activityutil.ConsolidateResult
		if activityutil.HasNonMonotonicTimestamps(streams) {
			res = activityutil.ConsolidateParsedStreams(streams, activityutil.ConflictSkip)
		} else {
			res = activityutil.ConsolidateStreamsByTime(streams, activityutil.ConflictSkip)
		}
		if dropped := res.Report.ExactDuplicates + res.Report.LosslessMerged; dropped > 0 {
			defaultStreamCopyMetrics().losslessConsolidatedTotal.Add(float64(dropped))
			slog.Debug("copyStreams: consolidated lossless duplicate stream points",
				"activity_id", activityID,
				"exact_duplicates", res.Report.ExactDuplicates,
				"lossless_merged", res.Report.LosslessMerged)
		}
		if res.Report.ConflictGroups > 0 {
			defaultStreamCopyMetrics().conflictsPreservedTotal.Add(float64(res.Report.ConflictGroups))
			slog.Warn("copyStreams: timestamp conflicts preserved",
				"activity_id", activityID,
				"conflict_groups", res.Report.ConflictGroups,
				"conflict_rows", res.Report.ConflictRows)
		}
		streams = res.Points
	}

	columns := []string{
		// Existing 15 columns (do not reorder)
		"time", "activity_id",
		"lat", "lng", "altitude_m", "speed_ms", "distance_m",
		"heart_rate", "power_w", "cadence", "temperature_c",
		"ground_contact_time_ms", "vertical_oscillation_mm", "stance_time_percent", "left_right_balance",
		// FIT SDK — Terrain & Movement (14)
		"respiration_rate", "stress_level",
		"grade_pct", "vertical_speed_ms", "gps_accuracy_m",
		"calories", "resistance", "total_cycles", "accumulated_power_w",
		"absolute_pressure_pa", "ascent_rate_ms", "time_from_course_s",
		"activity_type", "device_index",
		// FIT SDK — Running Dynamics extended (5)
		"step_length_mm", "vertical_ratio_pct", "stance_time_balance_pct",
		"cycle_length_m", "fractional_cadence",
		// FIT SDK — Pedal Analytics (7)
		"left_torque_effectiveness_pct", "right_torque_effectiveness_pct",
		"left_pedal_smoothness_pct", "right_pedal_smoothness_pct",
		"combined_pedal_smoothness_pct",
		"left_pco_mm", "right_pco_mm",
		// FIT SDK — Power Phase (8)
		"left_power_phase_start_deg", "left_power_phase_end_deg",
		"left_power_phase_peak_start_deg", "left_power_phase_peak_end_deg",
		"right_power_phase_start_deg", "right_power_phase_end_deg",
		"right_power_phase_peak_start_deg", "right_power_phase_peak_end_deg",
		// FIT SDK — Hemoglobin / Muscle Oxygen (6)
		"total_hemoglobin_conc", "total_hemoglobin_conc_min", "total_hemoglobin_conc_max",
		"saturated_hemoglobin_pct", "saturated_hemoglobin_pct_min", "saturated_hemoglobin_pct_max",
		// FIT SDK — E-Bike (5)
		"motor_power_w", "ebike_travel_range_km", "ebike_battery_level_pct",
		"ebike_assist_mode", "ebike_assist_level_pct",
		// FIT SDK — Health / Stress (4)
		"core_temperature_c", "enhanced_respiration_rate", "current_stress", "battery_soc_pct",
		// FIT SDK — MTB Metrics (2)
		"grit", "flow",
		// Garmin Stamina + GAP (3)
		"potential_stamina", "stamina", "gap_speed_ms",
		// FIT SDK — Racket / Ball Sports (3)
		"stroke_type", "zone", "ball_speed_ms",
		// FIT SDK — Diving (12)
		"depth_m", "next_stop_depth_m", "next_stop_time_s", "time_to_surface_s",
		"ndl_time_s", "cns_load_pct", "n2_load_pct", "air_time_remaining_s",
		"pressure_sac", "volume_sac", "rmv", "po2",
		// FIT SDK — GPS Metadata (1)
		"heading",
		// FIT SDK — Developer Fields (1)
		"developer_fields",
		// Phase 4b — Developer Field promotions (5)
		"radar_vehicle_count", "radar_nearest_range_m", "radar_total_count",
		"running_smoothness_pct", "glucose_mg_dl",
	}

	rows := make([][]any, len(streams))
	for i, s := range streams {
		rows[i] = []any{
			// Existing 15 columns (do not reorder)
			s.Time, activityID,
			s.Lat, s.Lng, s.AltitudeM, s.SpeedMS, s.DistanceM,
			s.HeartRate, s.PowerW, s.Cadence, s.TemperatureC,
			s.GroundContactTimeMs, s.VerticalOscillationMm, s.StanceTimePercent, s.LeftRightBalance,
			// FIT SDK — Terrain & Movement (14)
			s.RespirationRate, s.StressLevel,
			s.GradePct, s.VerticalSpeedMs, s.GpsAccuracyM,
			s.Calories, s.Resistance, s.TotalCycles, s.AccumulatedPowerW,
			s.AbsolutePressurePa, s.AscentRateMs, s.TimeFromCourseS,
			s.ActivityType, s.DeviceIndex,
			// FIT SDK — Running Dynamics extended (5)
			s.StepLengthMm, s.VerticalRatioPct, s.StanceTimeBalancePct,
			s.CycleLengthM, s.FractionalCadence,
			// FIT SDK — Pedal Analytics (7)
			s.LeftTorqueEffectivenessPct, s.RightTorqueEffectivenessPct,
			s.LeftPedalSmoothnessPct, s.RightPedalSmoothnessPct,
			s.CombinedPedalSmoothnessPct,
			s.LeftPcoMm, s.RightPcoMm,
			// FIT SDK — Power Phase (8)
			s.LeftPowerPhaseStartDeg, s.LeftPowerPhaseEndDeg,
			s.LeftPowerPhasePeakStartDeg, s.LeftPowerPhasePeakEndDeg,
			s.RightPowerPhaseStartDeg, s.RightPowerPhaseEndDeg,
			s.RightPowerPhasePeakStartDeg, s.RightPowerPhasePeakEndDeg,
			// FIT SDK — Hemoglobin / Muscle Oxygen (6)
			s.TotalHemoglobinConc, s.TotalHemoglobinConcMin, s.TotalHemoglobinConcMax,
			s.SaturatedHemoglobinPct, s.SaturatedHemoglobinPctMin, s.SaturatedHemoglobinPctMax,
			// FIT SDK — E-Bike (5)
			s.MotorPowerW, s.EbikeTravelRangeKm, s.EbikeBatteryLevelPct,
			s.EbikeAssistMode, s.EbikeAssistLevelPct,
			// FIT SDK — Health / Stress (4)
			s.CoreTemperatureC, s.EnhancedRespirationRate, s.CurrentStress, s.BatterySocPct,
			// FIT SDK — MTB Metrics (2)
			s.Grit, s.Flow,
			// Garmin Stamina + GAP (3)
			s.PotentialStamina, s.Stamina, s.GapSpeedMS,
			// FIT SDK — Racket / Ball Sports (3)
			s.StrokeType, s.Zone, s.BallSpeedMs,
			// FIT SDK — Diving (12)
			s.DepthM, s.NextStopDepthM, s.NextStopTimeS, s.TimeToSurfaceS,
			s.NdlTimeS, s.CnsLoadPct, s.N2LoadPct, s.AirTimeRemainingS,
			s.PressureSac, s.VolumeSac, s.Rmv, s.Po2,
			// FIT SDK — GPS Metadata (1)
			s.Heading,
			// FIT SDK — Developer Fields (1)
			storedDeveloperFields(s.DeveloperFields, s.DeveloperFieldsFormat),
			// Phase 4b — Developer Field promotions (5)
			s.RadarVehicleCount, s.RadarNearestRangeM, s.RadarTotalCount,
			s.RunningSmoothnessPct, s.GlucoseMgDl,
		}
	}

	_, err := q.CopyFrom(ctx,
		pgx.Identifier{"activity_streams"},
		columns,
		pgx.CopyFromRows(rows),
	)
	return err
}

// UpdateStreamSpeeds writes smoothed speed_ms values back to activity_streams.
// Uses a single UPDATE with unnest arrays for performance (~36k points in one query).
func (db *DB) UpdateStreamSpeeds(ctx context.Context, activityID string, streams []model.StreamPoint) error {
	times := make([]time.Time, 0, len(streams))
	speeds := make([]float64, 0, len(streams))
	for _, s := range streams {
		if s.SpeedMS == nil {
			continue
		}
		times = append(times, s.Time)
		speeds = append(speeds, *s.SpeedMS)
	}
	if len(times) == 0 {
		return nil
	}
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		if err := ConfigureStreamUpdateTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE activity_streams AS a
			SET speed_ms = v.speed
			FROM unnest($1::timestamptz[], $2::float8[]) AS v(t, speed)
			WHERE a.activity_id = $3 AND a.time = v.t`,
			times, speeds, activityID,
		); err != nil {
			return err
		}
		return bumpStreamsRevKeepTimesTx(ctx, tx, activityID)
	})
	if err != nil {
		return fmt.Errorf("update stream speeds: %w", err)
	}
	return nil
}

// GetStreams returns every stored stream row of the activity in time order.
func (db *DB) GetStreams(ctx context.Context, activityID string) ([]model.StreamResponse, error) {
	return getStreams(ctx, db.Pool, activityID)
}

// getStreams is GetStreams on q, bounded by the activity's stored stream
// time range when that is valid (loadActivityStreamRows).
func getStreams(ctx context.Context, q Querier, activityID string) ([]model.StreamResponse, error) {
	return getStreamsWithQuery(ctx, q, activityID,
		`SELECT `+streamPointColumnsSQL+` FROM activity_streams WHERE activity_id = $1`)
}

// getStreamsWithQuery shares stored-row decoding and lossless time bounds.
// Callers select a fixed query for either raw or account-bound stream rows.
func getStreamsWithQuery(ctx context.Context, q Querier, activityID, query string) ([]model.StreamResponse, error) {
	var streams []model.StreamResponse
	err := loadActivityStreamRows(ctx, q, activityID,
		query, ` ORDER BY time ASC`,
		nil, nil, func() { streams = nil },
		func(rows pgx.Rows) error {
			var s model.StreamResponse
			if err := rows.Scan(streamResponseScanDest(&s)...); err != nil {
				return fmt.Errorf("scan stream: %w", err)
			}
			s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
			streams = append(streams, s)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get streams: %w", err)
	}
	if streams == nil {
		streams = []model.StreamResponse{}
	}
	return streams, nil
}

// GetStreamPoints loads stream data for an activity as StreamPoint slices,
// which is the type required by activityutil.CalcMovingTime.
// All stored stream fields are returned (80+ columns).
func (db *DB) GetStreamPoints(ctx context.Context, activityID string) ([]model.StreamPoint, error) {
	return getStreamPoints(ctx, db.Pool, activityID)
}

// GetStreamPointsTx is GetStreamPoints within a caller-managed transaction.
func (db *DB) GetStreamPointsTx(ctx context.Context, tx pgx.Tx, activityID string) ([]model.StreamPoint, error) {
	return getStreamPoints(ctx, tx, activityID)
}

// getStreamPoints reads every stored row of the activity, bounded by its
// stored stream time range when that is valid (loadActivityStreamRows).
func getStreamPoints(ctx context.Context, q Querier, activityID string) ([]model.StreamPoint, error) {
	var streams []model.StreamPoint
	err := loadActivityStreamRows(ctx, q, activityID,
		`SELECT `+streamPointColumnsSQL+` FROM activity_streams WHERE activity_id = $1`, ` ORDER BY time ASC`,
		nil, nil, func() { streams = nil },
		func(rows pgx.Rows) error {
			var s model.StreamPoint
			if err := rows.Scan(streamPointScanDest(&s)...); err != nil {
				return fmt.Errorf("scan stream point: %w", err)
			}
			s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
			streams = append(streams, s)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get stream points: %w", err)
	}
	return streams, nil
}

// GetStreamPointsLightweight fetches only the 5 columns used by the best-effort
// compute functions: time, distance_m, altitude_m, power_w, gps_accuracy_m.
// This reduces network/memory overhead by ~16× compared to GetStreamPoints.
//
// It returns every stored row; best-effort recalculation reads the window
// rows with the effective cumulative distance through
// GetEffectiveStreamPointsLightweight.
func (db *DB) GetStreamPointsLightweight(ctx context.Context, activityID string) ([]model.StreamPointLight, error) {
	return getStreamPointsLightweight(ctx, db.Pool, activityID)
}

// getStreamPointsLightweight is GetStreamPointsLightweight on q, bounded by
// the stored stream time range when that is valid (loadActivityStreamRows).
func getStreamPointsLightweight(ctx context.Context, q Querier, activityID string) ([]model.StreamPointLight, error) {
	var points []model.StreamPointLight
	err := loadActivityStreamRows(ctx, q, activityID,
		`SELECT time, distance_m, altitude_m, power_w, gps_accuracy_m
		 FROM activity_streams
		 WHERE activity_id = $1`, `
		 ORDER BY time ASC`,
		nil, nil, func() { points = nil },
		func(rows pgx.Rows) error {
			var p model.StreamPointLight
			if err := rows.Scan(&p.Time, &p.DistanceM, &p.AltitudeM, &p.PowerW, &p.GpsAccuracyM); err != nil {
				return fmt.Errorf("scan stream point lightweight: %w", err)
			}
			points = append(points, p)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get stream points lightweight: %w", err)
	}
	if points == nil {
		points = []model.StreamPointLight{}
	}
	return points, nil
}

// CountStreamChannels returns the number of distinct non-NULL sensor channels
// present in the activity_streams for the given activity (0–6). Power and
// cadence count from the first value above 0, see activityutil.FillPower and
// activityutil.ClearIdleCadence.
func (db *DB) CountStreamChannels(ctx context.Context, activityID string) (int, error) {
	return countStreamChannels(ctx, db.Pool, activityID)
}

// countStreamChannels is CountStreamChannels on q, bounded by the stored
// stream time range when that is valid (loadActivityStreamRows). Without
// rows the count is 0, the aggregate's value over no rows.
func countStreamChannels(ctx context.Context, q Querier, activityID string) (int, error) {
	var count int
	err := loadActivityStreamRows(ctx, q, activityID, `
		SELECT
			(CASE WHEN COUNT(*) FILTER (WHERE heart_rate IS NOT NULL) > 0 THEN 1 ELSE 0 END) +
			(CASE WHEN COUNT(*) FILTER (WHERE cadence > 0) > 0 THEN 1 ELSE 0 END) +
			(CASE WHEN COUNT(*) FILTER (WHERE power_w > 0 OR `+DeveloperPowerSQL+` > 0) > 0 THEN 1 ELSE 0 END) +
			(CASE WHEN COUNT(*) FILTER (WHERE temperature_c IS NOT NULL) > 0 THEN 1 ELSE 0 END) +
			(CASE WHEN COUNT(*) FILTER (WHERE altitude_m IS NOT NULL) > 0 THEN 1 ELSE 0 END) +
			(CASE WHEN COUNT(*) FILTER (WHERE speed_ms IS NOT NULL) > 0 THEN 1 ELSE 0 END)
		FROM activity_streams WHERE activity_id = $1`, ``,
		nil, nil, func() { count = 0 },
		func(rows pgx.Rows) error { return rows.Scan(&count) })
	if err != nil {
		return 0, fmt.Errorf("count stream channels: %w", err)
	}
	return count, nil
}

// DeleteStreams removes all stream points for an activity under the activity's
// stream lock.
func (db *DB) DeleteStreams(ctx context.Context, activityID string) error {
	return db.DeleteStreamsLocked(ctx, activityID)
}

// DeleteStreamsTx removes all stream points for an activity within a
// caller-managed transaction holding the activity's stream lock. The caller
// must have called forceCustomPlanTx on tx.
func (db *DB) DeleteStreamsTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	return deleteStreams(ctx, tx, activityID)
}

func deleteStreams(ctx context.Context, q Querier, activityID string) error {
	// Lock the activity row before the delete: a concurrent writer's
	// streams_rev bump then waits for this transaction, so it cannot commit
	// rows this DELETE does not see and have them hidden by the empty stream
	// time range recorded below (see stream_time_range.go).
	if _, err := q.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR NO KEY UPDATE`, activityID); err != nil {
		return fmt.Errorf("lock activity for stream delete: %w", err)
	}
	tag, err := q.Exec(ctx, `DELETE FROM activity_streams WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete streams: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return markStreamTimeRangeEmptyTx(ctx, q, activityID)
	}
	return bumpStreamsRevAllDeletedTx(ctx, q, activityID)
}
