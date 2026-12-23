package database

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func importRouteWithSport(t *testing.T, db *DB, userID, sourceID, sportType string) string {
	t.Helper()
	platform := "garmin"
	id, err := db.CreateRouteFromImport(context.Background(), userID, &model.RouteImportData{
		Name:            "Imported " + sourceID,
		SportType:       sportType,
		Profile:         "outdoor",
		GeometryGeoJSON: `{"type":"LineString","coordinates":[[11.0,47.0],[11.1,47.1]]}`,
		WaypointsJSON:   "[]",
		SegmentsJSON:    "[]",
		SourcePlatform:  &platform,
		SourceID:        &sourceID,
	})
	if err != nil {
		t.Fatalf("CreateRouteFromImport(%q): %v", sportType, err)
	}
	return id
}

func routeSport(t *testing.T, db *DB, id, userID string) string {
	t.Helper()
	route, err := db.GetRoute(context.Background(), id, userID)
	if err != nil {
		t.Fatalf("GetRoute: %v", err)
	}
	if route.SubType != nil {
		return route.SportType + "/" + *route.SubType
	}
	return route.SportType
}

func TestCreateRouteFromImport_KeepsRoutesWithoutUsableSport(t *testing.T) {
	db := mapLayerTestDB(t)
	userID := insertTestUser(t, db)

	for i, raw := range []string{"unknown", "", "no_such_sport"} {
		id := importRouteWithSport(t, db, userID, fmt.Sprintf("open-%d", i), raw)
		if got := routeSport(t, db, id, userID); got != "unknown" {
			t.Errorf("sport %q stored as %q, want unknown", raw, got)
		}
	}
	known := importRouteWithSport(t, db, userID, "known", "hiking")
	if got := routeSport(t, db, known, userID); got != "hiking" {
		t.Errorf("known sport stored as %q", got)
	}

	if _, err := db.CreateRoute(context.Background(), &model.PlannedRoute{
		UserID: userID, Name: "planned", SportType: "unknown", Profile: "hiking",
		GeometryGeoJSON: `{"type":"LineString","coordinates":[[11.0,47.0],[11.1,47.1]]}`,
	}); err == nil {
		t.Error("a newly planned route was accepted without a sport")
	}
}

func TestAssignRouteSports_ChangesOnlyOwnOpenRoutes(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID, otherID := insertTestUser(t, db), insertTestUser(t, db)

	shared := importRouteWithSport(t, db, userID, "shared", "unknown")
	exception := importRouteWithSport(t, db, userID, "exception", "unknown")
	untouched := importRouteWithSport(t, db, userID, "untouched", "unknown")
	known := importRouteWithSport(t, db, userID, "known", "hiking")
	foreign := importRouteWithSport(t, db, otherID, "foreign", "unknown")

	mountain := "mountain"
	assigned, err := db.AssignRouteSports(ctx, userID, []RouteSportAssignment{
		{RouteID: strings.ToUpper(shared), SportType: "cycling"},
		{RouteID: exception, SportType: "cycling", SubType: &mountain},
		{RouteID: known, SportType: "cycling"},
		{RouteID: foreign, SportType: "cycling"},
		{RouteID: "not-an-id", SportType: "cycling"},
	})
	if err != nil {
		t.Fatalf("AssignRouteSports: %v", err)
	}
	if len(assigned) != 2 {
		t.Fatalf("assigned = %v, want the two open routes", assigned)
	}
	for _, check := range []struct{ id, owner, want string }{
		{shared, userID, "cycling"},
		{exception, userID, "cycling/mountain"},
		{untouched, userID, "unknown"},
		{known, userID, "hiking"},
		{foreign, otherID, "unknown"},
	} {
		if got := routeSport(t, db, check.id, check.owner); got != check.want {
			t.Errorf("route %s sport = %q, want %q", check.id, got, check.want)
		}
	}

	if _, err := db.AssignRouteSports(ctx, userID, []RouteSportAssignment{
		{RouteID: untouched, SportType: "hiking"},
		{RouteID: shared, SportType: "unknown"},
	}); err == nil {
		t.Error("an unusable sport was accepted")
	}
	if got := routeSport(t, db, untouched, userID); got != "unknown" {
		t.Errorf("rejected request still changed a route to %q", got)
	}
}
