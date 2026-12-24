package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ActivityTrack is the full-resolution track geometry response for an activity.
type ActivityTrack struct {
	PointCount  int             `json:"point_count"`
	Coordinates json.RawMessage `json:"coordinates"`
}

// GetActivityTrack returns the full-resolution track coordinates ([lng, lat],
// 6 decimal digits ≈ 0.11 m precision) stored in activity_tracks.track_full
// for activityID. Returns an empty ActivityTrack when no track row exists.
func (db *DB) GetActivityTrack(ctx context.Context, activityID string) (*ActivityTrack, error) {
	track, err := scanActivityTrack(db.Pool.QueryRow(ctx, `
        SELECT COALESCE(ST_NPoints(track_full), 0),
               COALESCE(ST_AsGeoJSON(track_full, 6), '')
        FROM activity_tracks
        WHERE activity_id = $1 AND track_full IS NOT NULL
    `, activityID))
	if err != nil {
		return nil, err
	}
	if track == nil {
		return &ActivityTrack{Coordinates: json.RawMessage(`[]`)}, nil
	}
	return track, nil
}

// GetOwnedActivityTrack reads only the authenticated account's activity and
// stored track under the request role. A nil result means no visible activity;
// an existing activity without a track returns empty coordinates.
func (db *DB) GetOwnedActivityTrack(ctx context.Context, userID, activityID string) (*ActivityTrack, error) {
	var track *ActivityTrack
	err := db.withRequestTx(ctx, userID, func(tx pgx.Tx, accountID string) error {
		var err error
		track, err = scanActivityTrack(tx.QueryRow(ctx, `
            SELECT COALESCE(ST_NPoints(t.track_full), 0),
                   COALESCE(ST_AsGeoJSON(t.track_full, 6), '')
            FROM activities a
            LEFT JOIN activity_tracks t ON t.activity_id = a.id
            WHERE a.id = $1 AND a.user_id = $2
        `, activityID, accountID))
		return err
	})
	if err != nil {
		return nil, err
	}
	return track, nil
}

func scanActivityTrack(row pgx.Row) (*ActivityTrack, error) {
	var pointCount int
	var geoJSONText string
	if err := row.Scan(&pointCount, &geoJSONText); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get activity track: %w", err)
	}
	if geoJSONText == "" {
		return &ActivityTrack{Coordinates: json.RawMessage(`[]`)}, nil
	}
	var geom struct {
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal([]byte(geoJSONText), &geom); err != nil {
		return nil, fmt.Errorf("parse activity track geojson: %w", err)
	}
	if len(geom.Coordinates) == 0 {
		return &ActivityTrack{Coordinates: json.RawMessage(`[]`)}, nil
	}
	return &ActivityTrack{
		PointCount:  pointCount,
		Coordinates: geom.Coordinates,
	}, nil
}

// RebuildActivityTrack atomically rebuilds track_full, track_simplified, bbox,
// point_count and the privacy mask from activity_streams under the activity's
// stream lock, resetting is_high_rate = false. When fewer than 2 valid GPS
// points remain, any stale activity_tracks row is deleted and
// activities.has_gps is cleared. Returns whether the activity still has at
// least 2 valid GPS points.
func (db *DB) RebuildActivityTrack(ctx context.Context, activityID string) (bool, error) {
	var hasGPS bool
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		hasGPS, err = rebuildActivityTrackTx(ctx, tx, activityID)
		return err
	})
	return hasGPS, err
}

func rebuildActivityTrackTx(ctx context.Context, tx pgx.Tx, activityID string) (bool, error) {
	// Bounded by the stored stream time range when that is valid
	// (loadActivityStreamRows); without rows the count is 0.
	var gpsCount int
	if err := loadActivityStreamRows(ctx, tx, activityID, `
		SELECT COUNT(*)
		FROM activity_streams
		WHERE activity_id = $1 AND lat IS NOT NULL AND lng IS NOT NULL`, ``,
		nil, nil, func() { gpsCount = 0 },
		func(rows pgx.Rows) error { return rows.Scan(&gpsCount) }); err != nil {
		return false, fmt.Errorf("rebuild activity track count: %w", err)
	}
	if gpsCount < 2 {
		if _, err := tx.Exec(ctx, `DELETE FROM activity_tracks WHERE activity_id = $1`, activityID); err != nil {
			return false, fmt.Errorf("rebuild activity track delete: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE activities
			SET has_gps = false, start_location = NULL, end_location = NULL
			WHERE id = $1
		`, activityID); err != nil {
			return false, fmt.Errorf("rebuild activity track clear has_gps: %w", err)
		}
		return false, refreshEffortZonesOfActivityTx(ctx, tx, activityID)
	}
	if err := ensureActivityTrackOn(ctx, tx, activityID); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureActivityTrack creates or updates the activity track from GPS streams,
// resetting is_high_rate = false and masking active privacy zones. The HAVING
// COUNT(*) >= 2 ensures degenerate single-point tracks are skipped.
func (db *DB) EnsureActivityTrack(ctx context.Context, activityID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return ensureActivityTrackOn(ctx, tx, activityID)
	})
}

func ensureActivityTrackOn(ctx context.Context, tx pgx.Tx, activityID string) error {
	if err := lockTrackRow(ctx, tx, activityID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		WITH pts AS (
			SELECT ST_SetSRID(ST_MakePoint(lng, lat), 4326) AS geom,
			       time AS ts
			FROM activity_streams
			WHERE activity_id = $1
			  AND lat IS NOT NULL AND lng IS NOT NULL
			ORDER BY time
		),
		track AS (
			SELECT ST_MakeLine(geom ORDER BY ts) AS full_track,
			       COUNT(*) AS cnt
			FROM pts
			HAVING COUNT(*) >= 2
		)
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count, is_high_rate, track_public)
		SELECT $1, full_track,
		       ST_Simplify(full_track, 0.0001),
		       ST_Envelope(ST_Expand(full_track, 0.0000001)),
		       cnt,
		       false,
		       `+maskedTrackSQL("full_track")+`
		FROM track
		ON CONFLICT (activity_id) DO UPDATE SET
		    track_full = EXCLUDED.track_full,
		    track_simplified = EXCLUDED.track_simplified,
		    bbox = EXCLUDED.bbox,
		    point_count = EXCLUDED.point_count,
		    is_high_rate = false,
		    track_public = EXCLUDED.track_public`,
		activityID)
	if err != nil {
		return err
	}
	return refreshEffortZonesOfActivityTx(ctx, tx, activityID)
}
