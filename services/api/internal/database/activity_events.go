package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// LoadActivityWindowTx reads the current recording under the caller's lock.
// Old recordings may only carry an elapsed total.
func LoadActivityWindowTx(ctx context.Context, tx pgx.Tx, userID, activityID string) (activitytime.Window, []model.EventRecord, error) {
	window, _, events, err := loadRecordingWindowTx(ctx, tx, userID, activityID, false)
	return window, events, err
}

// Keep the original bounds and the complete timer history together. A trim
// may start in a pause whose stop precedes every visible position.
func loadRecordingWindowTx(ctx context.Context, tx pgx.Tx, userID, activityID string, requireAccount bool) (activitytime.Window, bool, []model.EventRecord, error) {
	var start time.Time
	var end *time.Time
	var elapsed, timer *int
	err := tx.QueryRow(ctx, `SELECT started_at, ended_at, elapsed_time_s, timer_time_s
 FROM activities WHERE user_id = $1 AND id = $2
 AND (NOT $3 OR user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)`,
		userID, activityID, requireAccount).Scan(&start, &end, &elapsed, &timer)
	if err != nil {
		return activitytime.Window{}, false, nil, err
	}
	window, known := activitytime.Stored(start, end, elapsed, timer)
	rows, err := tx.Query(ctx, `SELECT timestamp, event_type FROM activity_events
 WHERE activity_id = $1 AND event = $2 ORDER BY timestamp, event_type DESC`, activityID, valueCheckEventTimer)
	if err != nil {
		return window, known, nil, err
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.EventRecord, error) {
		var event model.EventRecord
		err := row.Scan(&event.Timestamp, &event.EventType)
		return event, err
	})
	return window, known, events, err
}

func insertActivityEvents(ctx context.Context, q Querier, activityID string, events []model.EventRecord) error {
	if len(events) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	queueActivityEvents(batch, activityID, events)
	return q.SendBatch(ctx, batch).Close()
}

func queueActivityEvents(batch *pgx.Batch, activityID string, events []model.EventRecord) {
	for _, e := range events {
		batch.Queue(`
			INSERT INTO activity_events (
				activity_id, timestamp, event, event_type, event_group,
				data, front_gear_num, front_gear, rear_gear_num, rear_gear,
				radar_threat_level_max, radar_threat_count,
				radar_threat_avg_approach_speed_ms, radar_threat_max_approach_speed_ms,
				score, opponent_score, device_index, activity_type, start_timestamp
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8, $9, $10,
				$11, $12,
				$13, $14,
				$15, $16, $17, $18, $19
			)`,
			activityID, e.Timestamp, e.Event, e.EventType, e.EventGroup,
			e.Data, e.FrontGearNum, e.FrontGear, e.RearGearNum, e.RearGear,
			e.RadarThreatLevelMax, e.RadarThreatCount,
			e.RadarThreatAvgApproachSpeedMs, e.RadarThreatMaxApproachSpeedMs,
			e.Score, e.OpponentScore, e.DeviceIndex, e.ActivityType, e.StartTimestamp,
		)
	}
}

// GetOwnedActivityEvents reads an account's activity events under the request role.
func (db *DB) GetOwnedActivityEvents(ctx context.Context, userID, activityID string, limit, offset int) ([]model.EventRecord, error) {
	var records []model.EventRecord
	err := db.withOwnedActivityRequestTx(ctx, userID, activityID, func(tx pgx.Tx) error {
		var err error
		records, err = getActivityEvents(ctx, tx, activityID, limit, offset)
		return err
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

func getActivityEvents(ctx context.Context, tx pgx.Tx, activityID string, limit, offset int) ([]model.EventRecord, error) {
	rows, err := tx.Query(ctx, `
		SELECT timestamp, event, event_type, event_group,
			data, front_gear_num, front_gear, rear_gear_num, rear_gear,
			radar_threat_level_max, radar_threat_count,
			radar_threat_avg_approach_speed_ms, radar_threat_max_approach_speed_ms,
			score, opponent_score, device_index, activity_type, start_timestamp
		FROM public.activity_events e
		WHERE activity_id = $1 AND EXISTS (
			SELECT FROM public.activities a WHERE a.id = e.activity_id
			  AND e.timestamp >= a.started_at AND e.timestamp <= `+activitytime.RecordedUntilSQL+`)
		ORDER BY timestamp, event_type DESC, id
		LIMIT $2 OFFSET $3`,
		activityID, limit, offset,
	)
	if err != nil {
		return nil, fmt.Errorf("get activity events: %w", err)
	}
	defer rows.Close()

	var result []model.EventRecord
	for rows.Next() {
		var r model.EventRecord
		if err := rows.Scan(
			&r.Timestamp, &r.Event, &r.EventType, &r.EventGroup,
			&r.Data, &r.FrontGearNum, &r.FrontGear, &r.RearGearNum, &r.RearGear,
			&r.RadarThreatLevelMax, &r.RadarThreatCount,
			&r.RadarThreatAvgApproachSpeedMs, &r.RadarThreatMaxApproachSpeedMs,
			&r.Score, &r.OpponentScore, &r.DeviceIndex, &r.ActivityType, &r.StartTimestamp,
		); err != nil {
			return nil, fmt.Errorf("scan activity event: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get activity events: %w", err)
	}
	if result == nil {
		result = []model.EventRecord{}
	}
	return result, nil
}

const deleteTimerEventsSQL = `DELETE FROM activity_events WHERE activity_id=$1 AND event=$2`

// ReplaceTimerEventsTx synchronizes the timer transitions without disturbing
// other details. A split stores those of TimerEventsDuring its own interval.
// The caller applies totals in tx.
func ReplaceTimerEventsTx(ctx context.Context, tx pgx.Tx, id string, events []model.EventRecord, from, to time.Time) error {
	if _, err := tx.Exec(ctx, deleteTimerEventsSQL, id, valueCheckEventTimer); err != nil {
		return fmt.Errorf("replace timer events: %w", err)
	}
	return insertActivityEvents(ctx, tx, id, TimerEventsDuring(events, from, to))
}

// TimerEventsDuring returns the timer transitions between from and to, and at
// most one stop carried to the start. A zero to is open.
func TimerEventsDuring(events []model.EventRecord, from, to time.Time) []model.EventRecord {
	var filtered []model.EventRecord
	var last *model.EventRecord
	atStart := false
	for i := range events {
		e := &events[i]
		if e.Event != valueCheckEventTimer || !to.IsZero() && e.Timestamp.After(to) {
			continue
		}
		if e.Timestamp.Before(from) {
			switch e.EventType {
			case valueCheckEventTypeStart, valueCheckEventTypeStop, valueCheckEventTypeStopAll, valueCheckEventTypeStopDis, valueCheckEventTypeStopDisAl:
				// Starts follow stops with an identical timestamp.
				if last == nil || e.Timestamp.After(last.Timestamp) || e.Timestamp.Equal(last.Timestamp) && e.EventType == valueCheckEventTypeStart {
					last = e
				}
			}
			continue
		}
		atStart = atStart || e.Timestamp.Equal(from)
		filtered = append(filtered, *e)
	}
	if !atStart && last != nil && last.EventType != valueCheckEventTypeStart {
		filtered = append(filtered, model.EventRecord{Timestamp: from, Event: valueCheckEventTimer, EventType: last.EventType})
	}
	return filtered
}
