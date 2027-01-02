package database

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func routeGeomHashTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "route-hash-"+userID[:8], "route-hash-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &DB{Pool: pool}, userID
}

func TestCheckRouteByGeometryHashFromGeoJSONMatches3DGeometry(t *testing.T) {
	db, userID := routeGeomHashTestDB(t)
	ctx := context.Background()

	geom3D := `{"type":"LineString","coordinates":[[11.10000,47.10000,850.5],[11.11000,47.11000,920.2],[11.12000,47.10500,880.0]]}`
	geom3DDiffElev := `{"type":"LineString","coordinates":[[11.10000,47.10000,900.0],[11.11000,47.11000,970.0],[11.12000,47.10500,930.0]]}`
	geom2D := `{"type":"LineString","coordinates":[[11.10000,47.10000],[11.11000,47.11000],[11.12000,47.10500]]}`
	geomOther := `{"type":"LineString","coordinates":[[12.00000,48.00000,500.0],[12.01000,48.01000,550.0]]}`

	platform := "garmin"
	routeID, err := db.CreateRouteFromImport(ctx, userID, &model.RouteImportData{
		Name:            "Alpine Loop",
		SportType:       "cycling",
		Profile:         "outdoor",
		GeometryGeoJSON: geom3D,
		WaypointsJSON:   "[]",
		SegmentsJSON:    "[]",
		SourcePlatform:  &platform,
	})
	if err != nil {
		t.Fatalf("CreateRouteFromImport: %v", err)
	}

	// Exact same 3D GeoJSON must match the stored ST_Force2D geometry_hash.
	got, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, userID, geom3D)
	if err != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(3D): %v", err)
	}
	if got == nil || *got != routeID {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(3D) = %v, want %q", got, routeID)
	}

	// Same 2D path with different Z elevation must still match the 2D geometry hash.
	gotDiffElev, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, userID, geom3DDiffElev)
	if err != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(3D diff elev): %v", err)
	}
	if gotDiffElev == nil || *gotDiffElev != routeID {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(3D diff elev) = %v, want %q", gotDiffElev, routeID)
	}

	// Same 2D GeoJSON without elevation must match.
	got2D, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, userID, geom2D)
	if err != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(2D): %v", err)
	}
	if got2D == nil || *got2D != routeID {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(2D) = %v, want %q", got2D, routeID)
	}

	// Different geometry must not match.
	gotOther, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, userID, geomOther)
	if err != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(other): %v", err)
	}
	if gotOther != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(other) = %q, want nil", *gotOther)
	}

	// Another user's lookup must not match (user_id isolation).
	otherUserID := uuid.NewString()
	gotOtherUser, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, otherUserID, geom3D)
	if err != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(other user): %v", err)
	}
	if gotOtherUser != nil {
		t.Fatalf("CheckRouteByGeometryHashFromGeoJSON(other user) = %q, want nil", *gotOtherUser)
	}
}
