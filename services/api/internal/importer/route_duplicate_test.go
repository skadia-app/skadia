package importer

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCheckRouteDuplicateTier2Matches3DGeoJSON(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "route-dup-"+userID[:8], "route-dup-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	geom3D := `{"type":"LineString","coordinates":[[10.50000,46.50000,1200.0],[10.51000,46.51000,1350.5],[10.52000,46.50500,1290.0]]}`
	platform := "garmin"
	dist := 2500.0
	routeID, err := db.CreateRouteFromImport(ctx, userID, &model.RouteImportData{
		Name:            "Pass Crossing",
		SportType:       "hiking",
		Profile:         "outdoor",
		GeometryGeoJSON: geom3D,
		WaypointsJSON:   "[]",
		SegmentsJSON:    "[]",
		TotalDistanceM:  &dist,
		SourcePlatform:  &platform,
	})
	if err != nil {
		t.Fatalf("CreateRouteFromImport: %v", err)
	}

	// Empty sourceID skips Tier 1; Tier 2 (geometry_hash) must catch the 3D duplicate
	// before falling back to Tier 3 (hausdorff).
	dup, err := CheckRouteDuplicate(ctx, db, userID, platform, "", geom3D, dist, 100.0, 2.0)
	if err != nil {
		t.Fatalf("CheckRouteDuplicate: %v", err)
	}
	if dup == nil {
		t.Fatal("CheckRouteDuplicate = nil, want duplicate")
	}
	if dup.ExistingRouteID != routeID || dup.Confidence != "geometry_hash" {
		t.Fatalf("CheckRouteDuplicate = %+v, want {ExistingRouteID:%q Confidence:\"geometry_hash\"}", dup, routeID)
	}
}
