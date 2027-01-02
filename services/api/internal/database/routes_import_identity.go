package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CreateRouteFromImportIfAbsent gives Garmin imports without a supplied ID a
// stable geometry-derived source key. The existing source-key unique index
// makes a repeat a no-op, including two inserts of the same key. Other import
// callers retain CreateRouteFromImport's behavior. Different source platforms
// have separate keys; this is not cross-platform atomic deduplication.
func (db *DB) CreateRouteFromImportIfAbsent(ctx context.Context, userID string, r *model.RouteImportData) (id string, created bool, err error) {
	if r.SourcePlatform == nil || (*r.SourcePlatform != "garmin" && *r.SourcePlatform != "garmin_fit") {
		return "", false, fmt.Errorf("course import requires a Garmin source platform")
	}
	generated := r.SourceID == nil || *r.SourceID == ""
	if !generated {
		// A supplied Connect ID remains authoritative, as in the existing
		// importer. Never overwrite an existing route with that ID.
		found, err := db.CheckRouteBySource(ctx, userID, *r.SourcePlatform, *r.SourceID)
		if err != nil {
			return "", false, err
		}
		if found != nil {
			return *found, false, nil
		}
	}
	found, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, userID, r.GeometryGeoJSON)
	if err != nil {
		return "", false, err
	}
	if found != nil {
		return *found, false, nil
	}
	// Older Garmin records can have a 3D hash, an empty snapped-line hash,
	// or a name-derived source key. Restrict recovery to the account, source
	// family and intersecting spatial candidates, after the indexed lookup.
	found, err = db.findLegacyGarminRouteGeometry(ctx, userID, r.GeometryGeoJSON)
	if err != nil {
		return "", false, err
	}
	if found != nil {
		return *found, false, nil
	}
	incoming := *r
	var hash string
	if generated {
		if err := db.Pool.QueryRow(ctx, `SELECT `+routeGeometryHash("$1"), r.GeometryGeoJSON).Scan(&hash); err != nil {
			return "", false, fmt.Errorf("compute course identity: %w", err)
		}
		key := "geometry:v1:" + hash
		incoming.SourceID = &key
	}
	return db.insertRouteFromImportIfAbsent(ctx, userID, &incoming, generated)
}

// Keep insertion and its unique-key conflict result together, independently
// of the earlier best-effort geometry lookups.
func (db *DB) insertRouteFromImportIfAbsent(ctx context.Context, userID string, incoming *model.RouteImportData, generated bool) (id string, created bool, err error) {
	id, err = db.createRouteFromImport(ctx, userID, incoming, true)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	// An existing arbitrary legacy key must not hide an unrelated course.
	// Compare the canonical geometry before treating a generated-key
	// conflict as a repeat; never update the existing name or waypoints.
	var sameGeometry bool
	err = db.Pool.QueryRow(ctx, `SELECT id, `+routeGeometryHashExpression("geometry")+` = `+routeGeometryHash("$4")+`
		FROM planned_routes WHERE user_id=$1 AND source_platform=$2 AND source_id=$3`,
		userID, *incoming.SourcePlatform, *incoming.SourceID, incoming.GeometryGeoJSON).Scan(&id, &sameGeometry)
	if err != nil {
		return "", false, fmt.Errorf("read existing course identity: %w", err)
	}
	if generated && !sameGeometry {
		return "", false, fmt.Errorf("course source identity belongs to a different geometry")
	}
	return id, false, nil
}

func (db *DB) findLegacyGarminRouteGeometry(ctx context.Context, userID, geojson string) (*string, error) {
	var id string
	err := db.Pool.QueryRow(ctx, `SELECT id FROM planned_routes
		WHERE user_id=$1 AND source_platform IN ('garmin', 'garmin_fit')
		  AND geometry && ST_Expand(ST_Force2D(ST_GeomFromGeoJSON($2)), 0.00001)
		  AND `+routeGeometryHashExpression("geometry")+` = `+routeGeometryHash("$2")+`
		ORDER BY id LIMIT 1`, userID, geojson).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find legacy course geometry: %w", err)
	}
	return &id, nil
}
