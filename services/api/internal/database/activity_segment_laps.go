package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// segmentLapColumnsSQL is the column list of a segment lap without its activity,
// in the order of segmentLapFields.
const segmentLapColumnsSQL = `
	id, message_index, timestamp, start_time,
	name, uuid, status, manufacturer, sport, sub_sport,
	event, event_type, event_group, sport_event,
	start_lat, start_lng, end_lat, end_lng,
	nec_lat, nec_lng, swc_lat, swc_lng,
	total_elapsed_time_s, total_timer_time_s, total_moving_time_s, active_time_s,
	total_distance_m, total_ascent_m, total_descent_m,
	total_cycles, total_work_j,
	avg_altitude_m, max_altitude_m, min_altitude_m,
	total_fractional_ascent_m, total_fractional_descent_m,
	avg_speed_ms, max_speed_ms,
	avg_heart_rate, max_heart_rate, min_heart_rate,
	avg_cadence, max_cadence,
	avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
	avg_power_w, max_power_w, normalized_power_w, left_right_balance,
	avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct,
	max_pos_grade_pct, max_neg_grade_pct,
	avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
	max_pos_vertical_speed_ms, max_neg_vertical_speed_ms,
	avg_temperature_c, max_temperature_c, gps_accuracy_m,
	total_calories, total_fat_calories,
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
	front_gear_shift_count, rear_gear_shift_count,
	total_grit, total_flow, avg_grit, avg_flow,
	repetition_num, wkt_step_index`

// segmentLapFields returns the fields of one segment lap in the order of
// segmentLapColumnsSQL, as scan destinations and as the values to write.
func segmentLapFields(l *model.SegmentLapRecord) []any {
	return []any{
		&l.ID, &l.MessageIndex, &l.Timestamp, &l.StartTime,
		&l.Name, &l.UUID, &l.Status, &l.Manufacturer, &l.Sport, &l.SubSport,
		&l.Event, &l.EventType, &l.EventGroup, &l.SportEvent,
		&l.StartLat, &l.StartLng, &l.EndLat, &l.EndLng,
		&l.NecLat, &l.NecLng, &l.SwcLat, &l.SwcLng,
		&l.TotalElapsedTimeS, &l.TotalTimerTimeS, &l.TotalMovingTimeS, &l.ActiveTimeS,
		&l.TotalDistanceM, &l.TotalAscentM, &l.TotalDescentM,
		&l.TotalCycles, &l.TotalWorkJ,
		&l.AvgAltitudeM, &l.MaxAltitudeM, &l.MinAltitudeM,
		&l.TotalFractionalAscentM, &l.TotalFractionalDescentM,
		&l.AvgSpeedMs, &l.MaxSpeedMs,
		&l.AvgHeartRate, &l.MaxHeartRate, &l.MinHeartRate,
		&l.AvgCadence, &l.MaxCadence,
		&l.AvgFractionalCadence, &l.MaxFractionalCadence, &l.TotalFractionalCycles,
		&l.AvgPowerW, &l.MaxPowerW, &l.NormalizedPowerW, &l.LeftRightBalance,
		&l.AvgGradePct, &l.AvgPosGradePct, &l.AvgNegGradePct,
		&l.MaxPosGradePct, &l.MaxNegGradePct,
		&l.AvgPosVerticalSpeedMs, &l.AvgNegVerticalSpeedMs,
		&l.MaxPosVerticalSpeedMs, &l.MaxNegVerticalSpeedMs,
		&l.AvgTemperatureC, &l.MaxTemperatureC, &l.GpsAccuracyM,
		&l.TotalCalories, &l.TotalFatCalories,
		&l.AvgLeftTorqueEffectivenessPct, &l.AvgRightTorqueEffectivenessPct,
		&l.AvgLeftPedalSmoothnessPct, &l.AvgRightPedalSmoothnessPct,
		&l.AvgCombinedPedalSmoothnessPct,
		&l.AvgLeftPcoMm, &l.AvgRightPcoMm,
		&l.AvgLeftPowerPhaseStartDeg, &l.AvgLeftPowerPhaseEndDeg,
		&l.AvgLeftPowerPhasePeakStartDeg, &l.AvgLeftPowerPhasePeakEndDeg,
		&l.AvgRightPowerPhaseStartDeg, &l.AvgRightPowerPhaseEndDeg,
		&l.AvgRightPowerPhasePeakStartDeg, &l.AvgRightPowerPhasePeakEndDeg,
		&l.AvgPowerPositionW, &l.MaxPowerPositionW,
		&l.AvgCadencePosition, &l.MaxCadencePosition,
		&l.TimeStandingS, &l.StandCount,
		&l.FrontGearShiftCount, &l.RearGearShiftCount,
		&l.TotalGrit, &l.TotalFlow, &l.AvgGrit, &l.AvgFlow,
		&l.RepetitionNum, &l.WktStepIndex,
	}
}

func (db *DB) InsertActivitySegmentLaps(ctx context.Context, activityID string, laps []model.SegmentLapRecord) error {
	if len(laps) == 0 {
		return nil
	}

	batch := &pgx.Batch{}
	insert := `INSERT INTO activity_segment_laps (` + segmentLapColumnsSQL + `, activity_id)
		VALUES (` + sqlParameters(1, len(sqlColumnNames(segmentLapColumnsSQL))+1) + `)
		ON CONFLICT (activity_id, message_index) DO NOTHING`
	for i := range laps {
		batch.Queue(insert, append(segmentLapFields(&laps[i]), activityID)...)
	}

	br := db.Pool.SendBatch(ctx, batch)
	defer br.Close()

	for range laps {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("insert activity segment lap: %w", err)
		}
	}
	return nil
}

func (db *DB) DeleteActivitySegmentLaps(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM activity_segment_laps WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete activity segment laps: %w", err)
	}
	return nil
}

func (db *DB) GetActivitySegmentLaps(ctx context.Context, activityID string, limit, offset int) ([]model.SegmentLapRecord, error) {
	return getActivitySegmentLaps(ctx, db.Pool, activityID, limit, offset)
}

func getActivitySegmentLaps(ctx context.Context, q Querier, activityID string, limit, offset int) ([]model.SegmentLapRecord, error) {
	rows, err := q.Query(ctx, `
		SELECT `+segmentLapColumnsSQL+`
		FROM public.activity_segment_laps
		WHERE activity_id = $1
		ORDER BY message_index
		LIMIT $2 OFFSET $3`,
		activityID, limit, offset,
	)
	if err != nil {
		return nil, fmt.Errorf("get activity segment laps: %w", err)
	}
	defer rows.Close()

	var result []model.SegmentLapRecord
	for rows.Next() {
		var r model.SegmentLapRecord
		if err := rows.Scan(segmentLapFields(&r)...); err != nil {
			return nil, fmt.Errorf("scan activity segment lap: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get activity segment laps: %w", err)
	}
	if result == nil {
		result = []model.SegmentLapRecord{}
	}
	return result, nil
}
