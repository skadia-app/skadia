package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// privacyZoneSelectCols is the canonical SELECT column list for user_privacy_zones.
// Returns id, user_id, name, lat, lng, radius_m, color, is_active, created_at,
// zone_type, polygon_geojson (NULL when zone_type != 'polygon').
const privacyZoneSelectCols = `id, user_id, name,
	ST_Y(center) AS lat, ST_X(center) AS lng,
	radius_m, color, is_active, created_at,
	zone_type,
	CASE WHEN polygon IS NOT NULL THEN ST_AsGeoJSON(polygon) ELSE NULL END AS polygon_geojson`

// scanPrivacyZone scans a single row (from QueryRow or Rows) into a PrivacyZone.
func scanPrivacyZone(row pgx.Row) (model.PrivacyZone, error) {
	var z model.PrivacyZone
	err := row.Scan(&z.ID, &z.UserID, &z.Name, &z.Lat, &z.Lng,
		&z.RadiusM, &z.Color, &z.IsActive, &z.CreatedAt, &z.ZoneType,
		&z.Polygon)
	return z, err
}

// ListPrivacyZones returns all private zones for a user.
func (db *DB) ListPrivacyZones(ctx context.Context, userID string) ([]model.PrivacyZone, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+privacyZoneSelectCols+`
		FROM user_privacy_zones
		WHERE user_id = $1
		ORDER BY created_at`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list privacy zones: %w", err)
	}
	defer rows.Close()

	var zones []model.PrivacyZone
	for rows.Next() {
		z, err := scanPrivacyZone(rows)
		if err != nil {
			return nil, fmt.Errorf("scan privacy zone: %w", err)
		}
		zones = append(zones, z)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list privacy zones: %w", err)
	}
	if zones == nil {
		zones = []model.PrivacyZone{}
	}
	return zones, nil
}

// CreatePrivacyZone creates a new private zone.
// zoneType is 'circle' or 'polygon'. polygonGeoJSON is the GeoJSON string for polygon zones (nil for circles).
func (db *DB) CreatePrivacyZone(ctx context.Context, userID, name string, lat, lng float64, radiusM int, color string, zoneType string, polygonGeoJSON *string) (*model.PrivacyZone, error) {
	var zone *model.PrivacyZone
	err := db.withZoneCreation(ctx, userID, func(tx pgx.Tx) error {
		var err error
		zone, err = createPrivacyZoneOn(ctx, tx, userID, name, lat, lng, radiusM, color, zoneType, polygonGeoJSON)
		return err
	})
	if err != nil {
		return nil, err
	}
	return zone, nil
}

// Share the importer's name-check lock with manual creation. Manual edits
// may still use the same name as another zone.
func (db *DB) withZoneCreation(ctx context.Context, userID string, create func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`,
			dbutil.AdvisoryLockKey("privacy_zone_create:"+userID)); err != nil {
			return err
		}
		return create(tx)
	})
}

func createPrivacyZoneOn(ctx context.Context, q rowQuerier, userID, name string, lat, lng float64, radiusM int, color string, zoneType string, polygonGeoJSON *string) (*model.PrivacyZone, error) {
	var z model.PrivacyZone
	var err error
	if zoneType == "polygon" && polygonGeoJSON != nil {
		z, err = scanPrivacyZone(q.QueryRow(ctx, `
			INSERT INTO user_privacy_zones (user_id, name, center, radius_m, color, zone_type, polygon)
			VALUES ($1, $2, ST_SetSRID(ST_MakePoint($4, $3), 4326), $5, $6, 'polygon', ST_GeomFromGeoJSON($7))
			RETURNING `+privacyZoneSelectCols,
			userID, name, lat, lng, radiusM, color, *polygonGeoJSON,
		))
	} else {
		z, err = scanPrivacyZone(q.QueryRow(ctx, `
			INSERT INTO user_privacy_zones (user_id, name, center, radius_m, color, zone_type)
			VALUES ($1, $2, ST_SetSRID(ST_MakePoint($4, $3), 4326), $5, $6, 'circle')
			RETURNING `+privacyZoneSelectCols,
			userID, name, lat, lng, radiusM, color,
		))
	}
	if err != nil {
		return nil, fmt.Errorf("create privacy zone: %w", err)
	}
	return &z, nil
}

// ImportPrivacyZones saves a validated set of circles atomically. The same
// name may legitimately refer to a manually edited or disabled zone.
func (db *DB) ImportPrivacyZones(ctx context.Context, userID string, zones []model.PrivacyZone) (int, error) {
	created := 0
	err := db.withZoneCreation(ctx, userID, func(tx pgx.Tx) error {
		for _, zone := range zones {
			exists, err := privacyZoneExistsByName(ctx, tx, userID, zone.Name)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := createPrivacyZoneOn(ctx, tx, userID, zone.Name, zone.Lat, zone.Lng, zone.RadiusM,
				model.DefaultPrivacyZoneColor, "circle", nil); err != nil {
				return err
			}
			created++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return created, nil
}

// UpdatePrivacyZone updates an existing privacy zone.
func (db *DB) UpdatePrivacyZone(ctx context.Context, zoneID, userID string, update *model.PrivacyZoneUpdate) (*model.PrivacyZone, error) {
	var sets []string
	var args []any
	argIdx := 3
	args = append(args, zoneID, userID) // $1 = zoneID, $2 = userID

	if update.Name != nil {
		sets = append(sets, fmt.Sprintf("name = $%d", argIdx))
		args = append(args, *update.Name)
		argIdx++
	}
	if update.Lat != nil && update.Lng != nil {
		sets = append(sets, fmt.Sprintf("center = ST_SetSRID(ST_MakePoint($%d, $%d), 4326)", argIdx+1, argIdx))
		args = append(args, *update.Lat, *update.Lng)
		argIdx += 2
	}
	if update.RadiusM != nil {
		sets = append(sets, fmt.Sprintf("radius_m = $%d", argIdx))
		args = append(args, *update.RadiusM)
		argIdx++
	}
	if update.Color != nil {
		sets = append(sets, fmt.Sprintf("color = $%d", argIdx))
		args = append(args, *update.Color)
		argIdx++
	}
	if update.IsActive != nil {
		sets = append(sets, fmt.Sprintf("is_active = $%d", argIdx))
		args = append(args, *update.IsActive)
		argIdx++
	}
	if update.ZoneType != nil {
		sets = append(sets, fmt.Sprintf("zone_type = $%d", argIdx))
		args = append(args, *update.ZoneType)
		argIdx++
	}
	if update.Polygon != nil {
		sets = append(sets, fmt.Sprintf("polygon = ST_GeomFromGeoJSON($%d)", argIdx))
		args = append(args, *update.Polygon)
	}

	if len(sets) == 0 {
		return db.getPrivacyZone(ctx, zoneID, userID)
	}

	query := fmt.Sprintf(`
		UPDATE user_privacy_zones SET %s
		WHERE id = $1 AND user_id = $2
		RETURNING `+privacyZoneSelectCols,
		strings.Join(sets, ", "),
	)

	z, err := scanPrivacyZone(db.Pool.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update privacy zone: %w", err)
	}
	return &z, nil
}

func (db *DB) getPrivacyZone(ctx context.Context, zoneID, userID string) (*model.PrivacyZone, error) {
	z, err := scanPrivacyZone(db.Pool.QueryRow(ctx, `
		SELECT `+privacyZoneSelectCols+`
		FROM user_privacy_zones
		WHERE id = $1 AND user_id = $2`,
		zoneID, userID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get privacy zone: %w", err)
	}
	return &z, nil
}

// DeletePrivacyZone deletes a privacy zone.
func (db *DB) DeletePrivacyZone(ctx context.Context, zoneID, userID string) error {
	result, err := db.Pool.Exec(ctx,
		`DELETE FROM user_privacy_zones WHERE id = $1 AND user_id = $2`,
		zoneID, userID,
	)
	if err != nil {
		return fmt.Errorf("delete privacy zone: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("privacy zone not found")
	}
	return nil
}

// ComputeTrackPublic stores the public track of an activity: the full track
// with the user's active privacy zones cut out (skadia_privacy_mask_track).
// track_public is a MultiLineString that keeps every outside part in
// recording order; a zone in the middle of a route leaves a gap between two
// parts and is never bridged. A fully masked track is stored as
// MULTILINESTRING EMPTY so COALESCE(track_public, track_full) cannot fall back
// to the unmasked geometry. Without an active zone track_public is NULL.
func (db *DB) ComputeTrackPublic(ctx context.Context, activityID, userID string) error {
	return computeTrackPublicOn(ctx, db.Pool, activityID, userID)
}

// SyncTrackPublicIfNeeded recomputes track_public for activityID when userID
// has at least one active privacy zone. Returns any database error (fail-closed)
// so callers never proceed to heatmap rebuilds with an unmasked track.
func (db *DB) SyncTrackPublicIfNeeded(ctx context.Context, activityID, userID string) error {
	return syncTrackPublicIfNeededOn(ctx, db.Pool, activityID, userID)
}

// SyncTrackPublicIfNeededTx is the transactional variant of SyncTrackPublicIfNeeded.
func (db *DB) SyncTrackPublicIfNeededTx(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	return syncTrackPublicIfNeededOn(ctx, tx, activityID, userID)
}

func syncTrackPublicIfNeededOn(ctx context.Context, q Querier, activityID, userID string) error {
	var hasActiveZones bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM user_privacy_zones WHERE user_id = $1 AND is_active = true)`,
		userID,
	).Scan(&hasActiveZones); err != nil {
		return fmt.Errorf("check active privacy zones: %w", err)
	}
	if !hasActiveZones {
		return nil
	}
	return computeTrackPublicOn(ctx, q, activityID, userID)
}

func computeTrackPublicOn(ctx context.Context, q Querier, activityID, userID string) error {
	_, err := q.Exec(ctx, `
		UPDATE activity_tracks t
		SET track_public = CASE
			WHEN z.geom IS NULL THEN NULL
			ELSE skadia_privacy_mask_track(t.track_full, z.geom)
		END
		FROM (SELECT skadia_privacy_zones_geom($2::uuid) AS geom) z
		WHERE t.activity_id = $1`,
		activityID, userID,
	)
	if err != nil {
		return fmt.Errorf("compute track public: %w", err)
	}
	return nil
}

// ActivityTrackIntersectsActivePrivacyZones reports whether the stored full
// activity track touches any active privacy zone owned by the same user.
func (db *DB) ActivityTrackIntersectsActivePrivacyZones(ctx context.Context, userID, activityID string) (bool, error) {
	var intersects bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM activities a
			JOIN activity_tracks t ON t.activity_id = a.id
			WHERE a.id = $2
			  AND a.user_id = $1
			  AND t.track_full IS NOT NULL
			  AND ST_Intersects(t.track_full, skadia_privacy_zones_geom($1::uuid))
		)
	`, userID, activityID).Scan(&intersects)
	if err != nil {
		return false, fmt.Errorf("check source activity privacy-zone intersection: %w", err)
	}
	return intersects, nil
}

// RecomputeAllTrackPublic recalculates track_public for all activities of a
// user (see ComputeTrackPublic) and rebuilds their heatmap rows from it.
//
// Zone edits start this in the background, so two runs for the same user can
// overlap. Step 1 holds a per-user advisory lock and reads the zones only
// after acquiring it, so a run that started with an older zone set can never
// overwrite tracks masked with a newer one. Each heatmap rebuild reads the
// track_public committed at that moment, so the last run leaves the heatmap
// consistent with the latest zones.
func (db *DB) RecomputeAllTrackPublic(ctx context.Context, userID string) error {
	// Step 1: Recompute track_public for all user activities
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("recompute all track public: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`,
		dbutil.AdvisoryLockKey("track_public:"+userID),
	); err != nil {
		return fmt.Errorf("recompute all track public: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activity_tracks t
		SET track_public = m.geom
		FROM (
			SELECT t2.activity_id,
			       CASE
			           WHEN z.geom IS NULL THEN NULL
			           ELSE skadia_privacy_mask_track(t2.track_full, z.geom)
			       END AS geom
			FROM activity_tracks t2
			JOIN activities a ON a.id = t2.activity_id
			CROSS JOIN (SELECT skadia_privacy_zones_geom($1::uuid) AS geom) z
			WHERE a.user_id = $1
		) m
		WHERE t.activity_id = m.activity_id
		  AND t.track_public IS DISTINCT FROM m.geom`,
		userID,
	); err != nil {
		return fmt.Errorf("recompute all track public: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recompute all track public: commit: %w", err)
	}

	// Step 2: Rebuild heatmap_lines (including geom_3857 and teleport splits)
	// and heatmap_points for all tracked activities of this user so privacy
	// changes apply consistently to MVT tiles and point heatmaps.
	rows, err := db.Pool.Query(ctx, `
		SELECT t.activity_id::text
		FROM activity_tracks t
		JOIN activities a ON a.id = t.activity_id
		WHERE a.user_id = $1
		  AND t.track_full IS NOT NULL`,
		userID,
	)
	if err != nil {
		return fmt.Errorf("list activities for heatmap privacy refresh: %w", err)
	}
	var actIDs []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			rows.Close()
			return fmt.Errorf("scan activity id for heatmap privacy refresh: %w", scanErr)
		}
		actIDs = append(actIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate activities for heatmap privacy refresh: %w", err)
	}
	for _, actID := range actIDs {
		if err := db.RebuildHeatmapData(ctx, actID); err != nil {
			return fmt.Errorf("refresh heatmap for activity %s: %w", actID, err)
		}
	}
	db.InvalidateTerraIncognitaCache(ctx, userID)

	return nil
}

// GetPrivacyZoneCenter returns [lat, lon] for the center of a privacy zone.
func (db *DB) GetPrivacyZoneCenter(ctx context.Context, zoneID, userID string) ([2]float64, error) {
	var coords [2]float64
	err := db.Pool.QueryRow(ctx, `
		SELECT ST_Y(center), ST_X(center)
		FROM user_privacy_zones WHERE id = $1 AND user_id = $2`,
		zoneID, userID).Scan(&coords[0], &coords[1])
	return coords, err
}

// GetPrivacyZoneCenters returns centers for multiple zones as map[zoneID][lat, lon].
func (db *DB) GetPrivacyZoneCenters(ctx context.Context, zoneIDs []string, userID string) (map[string][2]float64, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, ST_Y(center), ST_X(center)
		FROM user_privacy_zones WHERE id = ANY($1) AND user_id = $2`,
		zoneIDs, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][2]float64, len(zoneIDs))
	for rows.Next() {
		var id string
		var coords [2]float64
		if err := rows.Scan(&id, &coords[0], &coords[1]); err != nil {
			return nil, err
		}
		result[id] = coords
	}
	return result, rows.Err()
}
