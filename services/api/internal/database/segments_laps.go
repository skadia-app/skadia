package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// InsertDetectedLaps batch-inserts detected laps for an activity.
func (db *DB) InsertDetectedLaps(ctx context.Context, activityID string, laps []model.DetectedLap) error {
	return insertDetectedLaps(ctx, db.Pool, activityID, laps)
}

// ReplaceDetectedLaps only retires the previous result once detection has
// succeeded. A failed insert restores the entire previous set.
func (db *DB) ReplaceDetectedLaps(ctx context.Context, userID, activityID string, laps []model.DetectedLap) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id=$1 AND user_id=$2 FOR NO KEY UPDATE`, activityID, userID).Scan(&one); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM activity_detected_laps WHERE activity_id=$1`, activityID); err != nil {
			return err
		}
		return insertDetectedLaps(ctx, tx, activityID, laps)
	})
}

func insertDetectedLaps(ctx context.Context, q Querier, activityID string, laps []model.DetectedLap) error {
	if len(laps) == 0 {
		return nil
	}
	for _, lap := range laps {
		_, err := q.Exec(ctx, `
			INSERT INTO activity_detected_laps (
				activity_id, lap_number, start_time, end_time, elapsed_time_s,
				distance_m, avg_speed_ms, avg_heart_rate, avg_power_w, avg_cadence,
				total_ascent_m, total_descent_m, start_lat, start_lng
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
			activityID, lap.LapNumber, lap.StartTime, lap.EndTime, lap.ElapsedTimeS,
			lap.DistanceM, lap.AvgSpeedMs, lap.AvgHeartRate, lap.AvgPowerW, lap.AvgCadence,
			lap.TotalAscentM, lap.TotalDescentM, lap.StartLat, lap.StartLng,
		)
		if err != nil {
			return fmt.Errorf("insert detected lap %d: %w", lap.LapNumber, err)
		}
	}
	return nil
}

// GetDetectedLaps returns all detected laps for an activity, ordered by lap number.
func (db *DB) GetDetectedLaps(ctx context.Context, activityID string) ([]model.DetectedLap, error) {
	return getDetectedLaps(ctx, db.Pool, activityID)
}

// GetOwnedDetectedLaps reads the stored laps in the activity owner's transaction.
func (db *DB) GetOwnedDetectedLaps(ctx context.Context, userID, activityID string) ([]model.DetectedLap, error) {
	return readOwnedActivityDetails(db, ctx, userID, activityID, func(ctx context.Context, tx pgx.Tx, id string) ([]model.DetectedLap, error) {
		return getDetectedLaps(ctx, tx, id)
	})
}

func getDetectedLaps(ctx context.Context, q Querier, activityID string) ([]model.DetectedLap, error) {
	rows, err := q.Query(ctx, `
		SELECT id, activity_id, lap_number, start_time, end_time, elapsed_time_s,
		       distance_m, avg_speed_ms, avg_heart_rate, avg_power_w, avg_cadence,
		       total_ascent_m, total_descent_m, start_lat, start_lng
		FROM activity_detected_laps
		WHERE activity_id = $1
		ORDER BY lap_number ASC`, activityID)
	if err != nil {
		return nil, fmt.Errorf("get detected laps: %w", err)
	}
	defer rows.Close()

	var laps []model.DetectedLap
	for rows.Next() {
		var l model.DetectedLap
		if err := rows.Scan(
			&l.ID, &l.ActivityID, &l.LapNumber, &l.StartTime, &l.EndTime, &l.ElapsedTimeS,
			&l.DistanceM, &l.AvgSpeedMs, &l.AvgHeartRate, &l.AvgPowerW, &l.AvgCadence,
			&l.TotalAscentM, &l.TotalDescentM, &l.StartLat, &l.StartLng,
		); err != nil {
			return nil, fmt.Errorf("scan detected lap: %w", err)
		}
		laps = append(laps, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get detected laps: %w", err)
	}
	if laps == nil {
		laps = []model.DetectedLap{}
	}
	return laps, nil
}

// DeleteDetectedLaps removes all detected laps for an activity.
func (db *DB) DeleteDetectedLaps(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM activity_detected_laps WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete detected laps: %w", err)
	}
	return nil
}

// LapDetectionEnabled defaults to enabled only when the owner has no setting.
func (db *DB) LapDetectionEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := db.Pool.QueryRow(ctx, `SELECT COALESCE((SELECT enable_lap_detection FROM user_enrichment_settings WHERE user_id=$1),true)`, userID).Scan(&enabled)
	return enabled, err
}

func (db *DB) IsLapDetectionEnabled(ctx context.Context, userID string) bool {
	enabled, err := db.LapDetectionEnabled(ctx, userID)
	return err == nil && enabled
}
