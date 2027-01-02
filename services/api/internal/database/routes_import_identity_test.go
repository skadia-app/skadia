package database

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestImportedCourseGeometryIdentity(t *testing.T) {
	db, user := routeGeomHashTestDB(t)
	ctx := t.Context()
	makeRoute := func(geometry string) *model.RouteImportData {
		return &model.RouteImportData{Name: "Shared course name", SportType: "cycling", Profile: "outdoor",
			GeometryGeoJSON: geometry, WaypointsJSON: `[{"poi_name":"Saved spring"}]`, SegmentsJSON: "[]", SourcePlatform: new("garmin_fit")}
	}
	first := makeRoute(`{"type":"LineString","coordinates":[[11,47,500],[11.01,47.01,600]]}`)
	id, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, first)
	if err != nil || !created {
		t.Fatalf("first course: id=%q created=%t err=%v", id, created, err)
	}
	second := makeRoute(`{"type":"LineString","coordinates":[[12,48,500],[12.01,48.01,600]]}`)
	other, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, second)
	if err != nil || !created || other == id {
		t.Fatalf("same name, different path: id=%q created=%t err=%v", other, created, err)
	}
	first.Name, first.WaypointsJSON = "New export label", "[]"
	repeat, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, first)
	if err != nil || created || repeat != id {
		t.Fatalf("repeat: id=%q created=%t err=%v", repeat, created, err)
	}
	var name, markers, key string
	if err := db.Pool.QueryRow(ctx, `SELECT name,waypoints::text,source_id FROM planned_routes WHERE id=$1`, id).Scan(&name, &markers, &key); err != nil {
		t.Fatal(err)
	}
	if name != "Shared course name" || !strings.Contains(markers, "Saved spring") || !strings.HasPrefix(key, "geometry:v1:") {
		t.Fatalf("repeat changed saved metadata: %q %q %q", name, markers, key)
	}
	_, otherUser := routeGeomHashTestDB(t)
	ownerCopy, created, err := db.CreateRouteFromImportIfAbsent(ctx, otherUser, first)
	if err != nil || !created || ownerCopy == id {
		t.Fatalf("other owner: id=%q created=%t err=%v", ownerCopy, created, err)
	}
}

func TestImportedCourseShortGeometryIdentity(t *testing.T) {
	db, user := routeGeomHashTestDB(t)
	ctx := t.Context()
	var ids []string
	for _, geometry := range []string{
		`{"type":"LineString","coordinates":[[11,47],[11.000001,47.000001]]}`,
		`{"type":"LineString","coordinates":[[12,48],[12.000001,48.000001]]}`,
		`{"type":"LineString","coordinates":[[13,49],[13,49]]}`,
	} {
		route := &model.RouteImportData{Name: "Short course", SportType: "cycling", Profile: "outdoor",
			GeometryGeoJSON: geometry, WaypointsJSON: "[]", SegmentsJSON: "[]", SourcePlatform: new("garmin")}
		// This is also the JSON importer's ordinary Tier-2 precheck.
		found, err := CheckRouteByGeometryHashFromGeoJSON(ctx, db.Pool, user, geometry)
		if err != nil || found != nil {
			t.Fatalf("new short path matched another location: %v, %v", found, err)
		}
		id, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, route)
		if err != nil || !created {
			t.Fatalf("short path: id=%q created=%t err=%v", id, created, err)
		}
		for _, previous := range ids {
			if previous == id {
				t.Fatal("different short paths shared an identity")
			}
		}
		ids = append(ids, id)
		repeat, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, route)
		if err != nil || created || repeat != id {
			t.Fatalf("short repeat: id=%q created=%t err=%v", repeat, created, err)
		}
	}
}

func TestImportedCourseLegacyIdentityAndNumericID(t *testing.T) {
	for _, legacyID := range []*string{nil, new("old-name-derived-key")} {
		t.Run("legacy_"+func() string {
			if legacyID == nil {
				return "missing_id"
			}
			return "named_id"
		}(), func(t *testing.T) {
			db, user := routeGeomHashTestDB(t)
			ctx := t.Context()
			geometry := `{"type":"LineString","coordinates":[[11,47,500],[11.01,47.01,600]]}`
			route := &model.RouteImportData{Name: "Saved legacy name", SportType: "cycling", Profile: "outdoor", GeometryGeoJSON: geometry,
				WaypointsJSON: `[{"poi_name":"Saved marker"}]`, SegmentsJSON: "[]", SourcePlatform: new("garmin_fit"), SourceID: legacyID}
			id, err := db.CreateRouteFromImport(ctx, user, route)
			if err != nil {
				t.Fatal(err)
			}
			// Historical imports hashed the incoming 3D geometry, although
			// the stored line is 2D. Recover that ordinary older record.
			if _, err := db.Pool.Exec(ctx, `UPDATE planned_routes SET geometry_hash=encode(digest(ST_AsEWKB(ST_SnapToGrid(ST_GeomFromGeoJSON($2),0.00001)),'sha256'),'hex') WHERE id=$1`, id, geometry); err != nil {
				t.Fatal(err)
			}
			incoming := *route
			incoming.SourcePlatform, incoming.SourceID, incoming.Name, incoming.WaypointsJSON = new("garmin"), nil, "New name", "[]"
			repeat, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, &incoming)
			if err != nil || created || repeat != id {
				t.Fatalf("legacy repeat: id=%q created=%t err=%v", repeat, created, err)
			}
			var name, markers string
			if err := db.Pool.QueryRow(ctx, `SELECT name,waypoints::text FROM planned_routes WHERE id=$1`, id).Scan(&name, &markers); err != nil {
				t.Fatal(err)
			}
			if name != "Saved legacy name" || !strings.Contains(markers, "Saved marker") {
				t.Fatalf("legacy metadata changed: %q %q", name, markers)
			}
		})
	}
	t.Run("supplied numeric ID", func(t *testing.T) {
		db, user := routeGeomHashTestDB(t)
		route := &model.RouteImportData{Name: "Numeric course", SportType: "cycling", Profile: "outdoor",
			GeometryGeoJSON: `{"type":"LineString","coordinates":[[11,47],[11.01,47.01]]}`,
			WaypointsJSON:   "[]", SegmentsJSON: "[]", SourcePlatform: new("garmin"), SourceID: new("900123")}
		id, created, err := db.CreateRouteFromImportIfAbsent(t.Context(), user, route)
		if err != nil || !created {
			t.Fatalf("numeric import: created=%t err=%v", created, err)
		}
		var key string
		if err := db.Pool.QueryRow(t.Context(), `SELECT source_id FROM planned_routes WHERE id=$1`, id).Scan(&key); err != nil || key != "900123" {
			t.Fatalf("numeric key=%q err=%v", key, err)
		}
		route.GeometryGeoJSON = `{"type":"LineString","coordinates":[[12,48],[12.01,48.01]]}`
		repeat, created, err := db.CreateRouteFromImportIfAbsent(t.Context(), user, route)
		if err != nil || created || repeat != id {
			t.Fatalf("known numeric ID: id=%q created=%t err=%v", repeat, created, err)
		}
	})
}

func TestImportedCourseSourceConflictKeepsStoredRecord(t *testing.T) {
	db, user := routeGeomHashTestDB(t)
	ctx := t.Context()
	route := &model.RouteImportData{Name: "Saved course", SportType: "cycling", Profile: "outdoor",
		GeometryGeoJSON: `{"type":"LineString","coordinates":[[11,47],[11.01,47.01]]}`,
		WaypointsJSON:   `[{"poi_name":"Saved marker"}]`, SegmentsJSON: "[]", SourcePlatform: new("garmin")}
	id, created, err := db.CreateRouteFromImportIfAbsent(ctx, user, route)
	if err != nil || !created {
		t.Fatalf("first course: created=%t err=%v", created, err)
	}
	var key string
	if err := db.Pool.QueryRow(ctx, `SELECT source_id FROM planned_routes WHERE id=$1`, id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	route.SourceID, route.Name, route.WaypointsJSON = &key, "Repeated export name", "[]"
	// Exercise the exact insertion boundary after its preliminary lookup:
	// this ordinary repeated insert deterministically takes ON CONFLICT.
	repeat, created, err := db.insertRouteFromImportIfAbsent(ctx, user, route, true)
	if err != nil || created || repeat != id {
		t.Fatalf("conflicting insert: id=%q created=%t err=%v", repeat, created, err)
	}
	// An older arbitrary key can coincide with the new key format. It must
	// not cause another path to replace that record or be called a repeat.
	route.GeometryGeoJSON = `{"type":"LineString","coordinates":[[12,48],[12.01,48.01]]}`
	if _, created, err := db.insertRouteFromImportIfAbsent(ctx, user, route, true); err == nil || created {
		t.Fatalf("unrelated geometry accepted: created=%t err=%v", created, err)
	}
	var count int
	var name, markers string
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM planned_routes WHERE user_id=$1`, user).Scan(&count); err != nil || count != 1 {
		t.Fatalf("rows=%d err=%v", count, err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT name,waypoints::text FROM planned_routes WHERE id=$1`, id).Scan(&name, &markers); err != nil {
		t.Fatal(err)
	}
	if name != "Saved course" || !strings.Contains(markers, "Saved marker") {
		t.Fatalf("conflict changed metadata: %q %q", name, markers)
	}
}

func TestImportedCourseRetainsProfileThatDeterminesSchema(t *testing.T) {
	db, user := routeGeomHashTestDB(t)
	id, err := db.CreateRouteFromImport(t.Context(), user, &model.RouteImportData{
		Name: "Profile", SportType: "cycling", Profile: "outdoor",
		GeometryGeoJSON: `{"type":"LineString","coordinates":[[1,2],[1,3]]}`,
		WaypointsJSON:   "[]", SegmentsJSON: `[{"mode":"routed"}]`,
		ElevationProfile: []byte(`[{"dist_m":0,"ele_m":null},{"dist_m":100,"ele_m":0}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRoute(t.Context(), id, user)
	if err != nil {
		t.Fatal(err)
	}
	if got.RouteSchemaVersion != 1 || t0SchemaVersion(got.Segments, got.ElevationProfile) != 1 {
		t.Fatal("import lost the profile used for its schema version")
	}
}
