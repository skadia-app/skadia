package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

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
	var (
		pointCount  int
		geoJSONText string
	)
	err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(ST_NPoints(track_full), 0),
		       COALESCE(ST_AsGeoJSON(track_full, 6), '')
		FROM activity_tracks
		WHERE activity_id = $1 AND track_full IS NOT NULL
	`, activityID).Scan(&pointCount, &geoJSONText)
	if errors.Is(err, pgx.ErrNoRows) {
		return &ActivityTrack{PointCount: 0, Coordinates: json.RawMessage(`[]`)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get activity track: %w", err)
	}
	if geoJSONText == "" {
		return &ActivityTrack{PointCount: 0, Coordinates: json.RawMessage(`[]`)}, nil
	}
	var geom struct {
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal([]byte(geoJSONText), &geom); err != nil {
		return nil, fmt.Errorf("parse activity track geojson: %w", err)
	}
	if len(geom.Coordinates) == 0 {
		return &ActivityTrack{PointCount: 0, Coordinates: json.RawMessage(`[]`)}, nil
	}
	return &ActivityTrack{
		PointCount:  pointCount,
		Coordinates: geom.Coordinates,
	}, nil
}

// RebuildActivityTrack atomically rebuilds track_full, track_simplified, bbox,
// and point_count from activity_streams under the activity's stream lock,
// resetting is_high_rate = false and clearing any stale track_public. When
// fewer than 2 valid GPS points remain, any stale activity_tracks row is
// deleted and activities.has_gps is cleared.
//
// Callers with a userID should prefer RebuildActivityTrackAndPublic so active
// privacy zones are re-applied atomically in the same transaction.
func (db *DB) RebuildActivityTrack(ctx context.Context, activityID string) error {
	_, err := db.rebuildActivityTrack(ctx, activityID, "")
	return err
}

// RebuildActivityTrackAndPublic atomically rebuilds activity_tracks from
// activity_streams under the activity's stream lock AND re-applies active user
// privacy zones in the same transaction (fail-closed: any privacy lookup or
// masking error rolls back the entire transaction so track_public is never left
// NULL when active zones exist). Returns whether the rebuilt activity still has
// at least 2 valid GPS points.
func (db *DB) RebuildActivityTrackAndPublic(ctx context.Context, activityID, userID string) (bool, error) {
	return db.rebuildActivityTrack(ctx, activityID, userID)
}

func (db *DB) rebuildActivityTrack(ctx context.Context, activityID, userID string) (bool, error) {
	var hasGPS bool
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		hasGPS, err = rebuildActivityTrackTx(ctx, tx, activityID, userID)
		return err
	})
	return hasGPS, err
}

func rebuildActivityTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string) (bool, error) {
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
		return false, nil
	}
	if err := ensureActivityTrackOn(ctx, tx, activityID); err != nil {
		return false, err
	}
	if userID != "" {
		if err := syncTrackPublicIfNeededOn(ctx, tx, activityID, userID); err != nil {
			return false, err
		}
	}
	return true, nil
}

// EnsureActivityTrack creates or updates the activity track from GPS streams,
// resetting is_high_rate = false and track_public = NULL so stale privacy-masked
// tracks are never kept. The HAVING COUNT(*) >= 2 ensures degenerate single-point
// tracks are skipped.
func (db *DB) EnsureActivityTrack(ctx context.Context, activityID string) error {
	return ensureActivityTrackOn(ctx, db.Pool, activityID)
}

func ensureActivityTrackOn(ctx context.Context, q Querier, activityID string) error {
	_, err := q.Exec(ctx, `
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
		       NULL
		FROM track
		ON CONFLICT (activity_id) DO UPDATE SET
		    track_full = EXCLUDED.track_full,
		    track_simplified = EXCLUDED.track_simplified,
		    bbox = EXCLUDED.bbox,
		    point_count = EXCLUDED.point_count,
		    is_high_rate = false,
		    track_public = NULL`,
		activityID)
	return err
}

// RebuildHeatmapData deletes and re-inserts both heatmap_lines and heatmap_points
// for a single activity after its track geometry has changed (e.g. following a
// GPS merge). Runs eligibility check, delete, and insert inside one transaction
// holding a parent-row FOR NO KEY UPDATE lock on activities so concurrent
// rebuilds cannot duplicate rows, concurrent flag updates cannot race with the
// rebuild, and concurrent activity deletion cannot AB-BA deadlock or hit a
// foreign-key violation. Returns nil when the activity no longer exists.
func (db *DB) RebuildHeatmapData(ctx context.Context, activityID string) error {
	var (
		userID                     string
		hasGPS, excludePre, secPre bool
	)
	if err := db.Pool.QueryRow(ctx,
		`SELECT user_id::text, has_gps, exclude_from_heatmap, is_group_secondary FROM activities WHERE id = $1`,
		activityID,
	).Scan(&userID, &hasGPS, &excludePre, &secPre); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("rebuild heatmap data: load activity: %w", err)
	}
	intervalM := 20 // default
	if hasGPS && !excludePre && !secPre {
		if v, err := db.GetUserHeatmapInterval(ctx, userID); err == nil {
			intervalM = v
		}
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("rebuild heatmap data: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('skadia_heatmap_activity'), hashtext($1::text))`,
		activityID,
	); err != nil {
		return fmt.Errorf("rebuild heatmap data: advisory lock: %w", err)
	}

	var isVirtual, excludeHeatmap, isGroupSecondary bool
	if err := tx.QueryRow(ctx,
		`SELECT has_gps, is_virtual, exclude_from_heatmap, is_group_secondary FROM activities WHERE id = $1 FOR NO KEY UPDATE`,
		activityID,
	).Scan(&hasGPS, &isVirtual, &excludeHeatmap, &isGroupSecondary); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("rebuild heatmap data: lock activity: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, activityID); err != nil {
		return fmt.Errorf("rebuild heatmap data: clear lines: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, activityID); err != nil {
		return fmt.Errorf("rebuild heatmap data: clear points: %w", err)
	}

	if hasGPS && !isVirtual && !excludeHeatmap && !isGroupSecondary {
		if err := insertHeatmapRebuildTx(ctx, tx, activityID, intervalM); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RestoreHeatmapDataIfMissing rebuilds heatmap_lines and heatmap_points for an
// activity only when the activity is eligible for the heatmap (GPS, not
// excluded, not a group secondary) and at least one of the two tables has no
// rows for it. Eligibility and the missing-row check run in the same
// transaction as the rebuild, holding a share lock on the activity row, so a
// concurrent group change cannot turn a restore into a delete. Unlike
// RebuildHeatmapData it never removes rows of an ineligible activity. Returns
// whether rows were written.
func (db *DB) RestoreHeatmapDataIfMissing(ctx context.Context, activityID string) (bool, error) {
	var userID string
	if err := db.Pool.QueryRow(ctx,
		`SELECT user_id::text FROM activities WHERE id = $1`, activityID,
	).Scan(&userID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("restore heatmap data: load activity: %w", err)
	}
	intervalM, err := db.GetUserHeatmapInterval(ctx, userID)
	if err != nil {
		intervalM = 20
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("restore heatmap data: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var eligibleAndMissing bool
	if err := tx.QueryRow(ctx, `
		SELECT a.has_gps
		   AND NOT a.exclude_from_heatmap
		   AND NOT a.is_group_secondary
		   AND (NOT EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = a.id)
		        OR NOT EXISTS (SELECT 1 FROM heatmap_points h WHERE h.activity_id = a.id))
		  FROM activities a
		 WHERE a.id = $1
		   FOR SHARE OF a`, activityID,
	).Scan(&eligibleAndMissing); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("restore heatmap data: check eligibility: %w", err)
	}
	if !eligibleAndMissing {
		return false, nil
	}

	// Replace a partial set (only lines or only points) in full.
	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, activityID); err != nil {
		return false, fmt.Errorf("restore heatmap data: clear lines: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, activityID); err != nil {
		return false, fmt.Errorf("restore heatmap data: clear points: %w", err)
	}
	if err := insertHeatmapRebuildTx(ctx, tx, activityID, intervalM); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("restore heatmap data: commit: %w", err)
	}
	return true, nil
}

// insertHeatmapRebuildTx decomposes the activity track once and inserts
// heatmap_lines and heatmap_points inside tx. The caller removes old rows.
func insertHeatmapRebuildTx(ctx context.Context, tx pgx.Tx, activityID string, intervalM int) error {
	// Step 1: Shared track decomposition into temp table.
	_, err := tx.Exec(ctx, `
		CREATE TEMP TABLE _heatmap_rebuild ON COMMIT DROP AS
		SELECT l.geom
		FROM activity_tracks t
		CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) AS l(geom)
		WHERE t.activity_id = $1
		  AND t.track_full IS NOT NULL`,
		activityID,
	)
	if err != nil {
		return fmt.Errorf("rebuild heatmap data: create temp table: %w", err)
	}

	// Step 2: Insert into heatmap_lines.
	_, err = tx.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		SELECT a.user_id, $1, a.sport_type, a.sub_type, r.geom, ST_Transform(r.geom, 3857), a.started_at::date
		FROM _heatmap_rebuild r
		CROSS JOIN activities a
		WHERE a.id = $1
		  AND r.geom IS NOT NULL`,
		activityID,
	)
	if err != nil {
		return fmt.Errorf("rebuild heatmap data: insert lines: %w", err)
	}

	// Step 3: Insert into heatmap_points (with ST_Segmentize).
	_, err = tx.Exec(ctx, `
		INSERT INTO heatmap_points (user_id, activity_id, sport_type, sub_type, activity_date, geom)
		SELECT a.user_id, $1, a.sport_type, a.sub_type, a.started_at::date,
		       (ST_DumpPoints(ST_Segmentize(r.geom::geography, $2)::geometry)).geom
		FROM _heatmap_rebuild r
		CROSS JOIN activities a
		WHERE a.id = $1
		  AND r.geom IS NOT NULL`,
		activityID, intervalM,
	)
	if err != nil {
		return fmt.Errorf("rebuild heatmap data: insert points: %w", err)
	}

	return nil
}

// BatchTrackIntersectsCircle checks which activities have tracks intersecting a circle.
func (db *DB) BatchTrackIntersectsCircle(ctx context.Context, activityIDs []string, lat, lon, radiusM float64) (map[string]bool, error) {
	return batchTrackIntersectsCircleQ(ctx, db.Pool, activityIDs, lat, lon, radiusM)
}

func (db *DB) BatchTrackIntersectsCircleTx(ctx context.Context, tx pgx.Tx, activityIDs []string, lat, lon, radiusM float64) (map[string]bool, error) {
	return batchTrackIntersectsCircleQ(ctx, tx, activityIDs, lat, lon, radiusM)
}

func batchTrackIntersectsCircleQ(ctx context.Context, q dbQueryer, activityIDs []string, lat, lon, radiusM float64) (map[string]bool, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT activity_id, ST_DWithin(
			track_simplified::geography,
			ST_SetSRID(ST_MakePoint($1, $2), 4326)::geography,
			$3
		) FROM activity_tracks WHERE activity_id = ANY($4)`,
		lon, lat, radiusM, activityIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool, len(activityIDs))
	for rows.Next() {
		var id string
		var intersects bool
		if err := rows.Scan(&id, &intersects); err != nil {
			return nil, err
		}
		result[id] = intersects
	}
	return result, rows.Err()
}

// BatchDwellInCircle checks which activities have GPS points dwelling within a circle
// for at least minDwellSeconds. Dwell is determined by: time span of low-speed
// (< 3 m/s ≈ 10 km/h) GPS points within the geofence exceeds the threshold.
func (db *DB) BatchDwellInCircle(ctx context.Context, activityIDs []string, lat, lon, radiusM float64, minDwellSeconds int) (map[string]bool, error) {
	return batchDwellInCircleQ(ctx, db.Pool, activityIDs, lat, lon, radiusM, minDwellSeconds)
}

func (db *DB) BatchDwellInCircleTx(ctx context.Context, tx pgx.Tx, activityIDs []string, lat, lon, radiusM float64, minDwellSeconds int) (map[string]bool, error) {
	return batchDwellInCircleQ(ctx, tx, activityIDs, lat, lon, radiusM, minDwellSeconds)
}

func batchDwellInCircleQ(ctx context.Context, q dbQueryer, activityIDs []string, lat, lon, radiusM float64, minDwellSeconds int) (map[string]bool, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	// Bounding box pre-filter: ~0.002° lat ≈ 220m, adjust by radius
	degLat := radiusM / 111000.0
	degLon := radiusM / (111000.0 * math.Cos(lat*math.Pi/180))

	// Bounding-box pre-filter for index usage, then precise Haversine check.
	// HAVING COUNT(*) >= 30 prevents false positives from brief pass-throughs
	// (e.g. two traffic light stops hours apart would have MAX-MIN >> 30min
	// but only 2-5 low-speed points each).
	rows, err := q.Query(ctx, `
		SELECT activity_id,
			MAX(time) - MIN(time) >= make_interval(secs => $5::float)
		FROM activity_streams
		WHERE activity_id = ANY($6)
		AND lat IS NOT NULL AND lng IS NOT NULL
		AND lat BETWEEN ($1 - $3) AND ($1 + $3)
		AND lng BETWEEN ($2 - $4) AND ($2 + $4)
		AND (speed_ms IS NULL OR speed_ms < 3.0)
		AND (2 * 6371000 * ASIN(SQRT(
			POWER(SIN(RADIANS(lat - $1) / 2), 2) +
			COS(RADIANS($1)) * COS(RADIANS(lat)) *
			POWER(SIN(RADIANS(lng - $2) / 2), 2)
		))) <= $7
		GROUP BY activity_id
		HAVING COUNT(*) >= 30`,
		lat, lon, degLat, degLon, float64(minDwellSeconds), activityIDs, radiusM)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool, len(activityIDs))
	for rows.Next() {
		var id string
		var dwells bool
		if err := rows.Scan(&id, &dwells); err != nil {
			return nil, err
		}
		result[id] = dwells
	}
	return result, rows.Err()
}

// BatchTrackIntersectsPolygon checks which activities have tracks intersecting a GeoJSON polygon.
func (db *DB) BatchTrackIntersectsPolygon(ctx context.Context, activityIDs []string, geoJSONPolygon string) (map[string]bool, error) {
	return batchTrackIntersectsPolygonQ(ctx, db.Pool, activityIDs, geoJSONPolygon)
}

func (db *DB) BatchTrackIntersectsPolygonTx(ctx context.Context, tx pgx.Tx, activityIDs []string, geoJSONPolygon string) (map[string]bool, error) {
	return batchTrackIntersectsPolygonQ(ctx, tx, activityIDs, geoJSONPolygon)
}

func batchTrackIntersectsPolygonQ(ctx context.Context, q dbQueryer, activityIDs []string, geoJSONPolygon string) (map[string]bool, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT activity_id, ST_Intersects(
			track_simplified,
			ST_SetSRID(ST_GeomFromGeoJSON($1), 4326)
		) FROM activity_tracks WHERE activity_id = ANY($2)`,
		geoJSONPolygon, activityIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool, len(activityIDs))
	for rows.Next() {
		var id string
		var intersects bool
		if err := rows.Scan(&id, &intersects); err != nil {
			return nil, err
		}
		result[id] = intersects
	}
	return result, rows.Err()
}
