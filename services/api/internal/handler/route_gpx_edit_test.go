package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

func originalRouteFixture() model.PlannedRoute {
	const profile = `[{"dist_m":0,"ele_m":0},{"dist_m":111.1949266,"ele_m":null},{"dist_m":222.3898533,"ele_m":-3}]`
	return model.PlannedRoute{Name: "Loop", SportType: "hiking", Profile: "hiking",
		GeometryGeoJSON: `{"type":"LineString","coordinates":[[0,0],[0.0010000000001,0],[0,0]]}`,
		Waypoints:       []model.RouteWaypoint{{ID: "a", Type: "start"}, {ID: "b", Type: "end"}},
		Segments: []model.RouteSegment{{FromWaypoint: "a", ToWaypoint: "b", Mode: "routed", GPXOriginal: true, DistanceM: 222.3898533,
			Geometry:         &model.GeoJSONLineString{Type: "LineString", Coordinates: [][]float64{{0, 0}, {.0010000000001, 0}, {0, 0}}},
			ElevationProfile: json.RawMessage(profile)}},
		TotalDistanceM: new(222.3898533), ElevationProfile: json.RawMessage(profile)}
}

func TestGPXExportGapsAndZero(t *testing.T) {
	r := originalRouteFixture()
	var out bytes.Buffer
	writeRouteGPX(&out, &r)
	if strings.Count(out.String(), "<trkpt ") != 3 || strings.Count(out.String(), "<ele>") != 2 ||
		!strings.Contains(out.String(), "<ele>0.0</ele>") || !strings.Contains(out.String(), "<ele>-3.0</ele>") {
		t.Fatal(out.String())
	}
}

func TestGPXMetadataPatch(t *testing.T) {
	name := strings.Repeat("🌲", 200)
	for _, invalid := range []string{`"  "`, `"` + name + `x"`, `null`, "\"\xff\""} {
		r := originalRouteFixture()
		if err := patchPlannedRoute(&r, map[string]json.RawMessage{"name": []byte(invalid)}); err == nil {
			t.Fatal("invalid original name accepted")
		}
	}
	r := originalRouteFixture()
	if err := patchPlannedRoute(&r, map[string]json.RawMessage{"estimated_time_min": []byte("-1")}); err == nil {
		t.Fatal("negative duration accepted")
	}
	r = originalRouteFixture()
	raw, _ := json.Marshal("  " + name + "  ")
	if err := patchPlannedRoute(&r, map[string]json.RawMessage{"name": raw}); err != nil || r.Name != name {
		t.Fatalf("valid name after trimming: %v", err)
	}
	if !bytes.Equal(r.ElevationProfile, originalRouteFixture().ElevationProfile) {
		t.Fatal("metadata edit rewrote the original profile")
	}
}

func splitOriginalPatch(r model.PlannedRoute, replaceLast bool) map[string]json.RawMessage {
	first, last := r.Segments[0], r.Segments[0]
	coords := first.Geometry.Coordinates
	first.ToWaypoint, last.FromWaypoint = "via", "via"
	first.DistanceM, last.DistanceM = 111.1949266, 111.1949266
	first.Geometry = &model.GeoJSONLineString{Type: "LineString", Coordinates: coords[:2]}
	last.Geometry = &model.GeoJSONLineString{Type: "LineString", Coordinates: coords[1:]}
	first.ElevationProfile = json.RawMessage(`[{"dist_m":0,"ele_m":0},{"dist_m":111.1949266,"ele_m":null}]`)
	last.ElevationProfile = json.RawMessage(`[{"dist_m":0,"ele_m":null},{"dist_m":111.1949266,"ele_m":-3}]`)
	fields := map[string]json.RawMessage{"gpx_edit_version": []byte("1")}
	if replaceLast {
		last.GPXOriginal = false
		last.Geometry.Coordinates = [][]float64{coords[1], {.0015, .0001}, coords[2]}
		last.ElevationProfile = json.RawMessage(`[{"dist_m":0,"ele_m":12},{"dist_m":111.1949266,"ele_m":5}]`)
		line, _ := json.Marshal(model.GeoJSONLineString{Type: "LineString", Coordinates: append(coords[:1:1], last.Geometry.Coordinates...)})
		fields["geometry_geojson"], _ = json.Marshal(string(line))
		fields["elevation_profile"] = []byte(`[{"dist_m":0,"ele_m":0},{"dist_m":111.1949266,"ele_m":null},{"dist_m":222.3898533,"ele_m":5}]`)
	}
	fields["segments"], _ = json.Marshal([]model.RouteSegment{first, last})
	fields["waypoints"], _ = json.Marshal([]model.RouteWaypoint{
		r.Waypoints[0], {ID: "via", Type: "via", LatLng: [2]float64{0, coords[1][0]}}, r.Waypoints[1],
	})
	return fields
}

func TestGPXPartialReplacement(t *testing.T) {
	for _, split := range []bool{false, true} {
		for _, confirmed := range []bool{false, true} {
			r := originalRouteFixture()
			r.Segments[0].Geometry.Coordinates[2][0] = .002
			r.Waypoints[1].LatLng[1] = .002
			line, _ := json.Marshal(r.Segments[0].Geometry)
			r.GeometryGeoJSON = string(line)
			fields := splitOriginalPatch(r, true)
			if split {
				if err := patchPlannedRoute(&r, splitOriginalPatch(r, false)); err != nil {
					t.Fatal(err)
				}
			}
			if confirmed {
				fields["replace_gpx_original"] = []byte("true")
			}
			err := patchPlannedRoute(&r, fields)
			if !confirmed {
				if !errors.Is(err, routing.ErrGPXReplacement) {
					t.Fatalf("unconfirmed replacement: %v", err)
				}
				continue
			}
			if err != nil || len(r.Segments) != 2 || !r.Segments[0].GPXOriginal || r.Segments[1].GPXOriginal ||
				r.TotalElevationGain != nil || r.TotalElevationLoss != nil {
				t.Fatalf("partial replacement lost retained original or gap: %v", err)
			}
		}
	}
}

func TestGPXProtectedWrites(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	ctx := t.Context()
	r := originalRouteFixture()
	raw, _ := json.Marshal(r)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/routes", bytes.NewReader(raw))
	w := httptest.NewRecorder()
	h.CreateRoute(w, req.WithContext(withUserAndAdmin(ctx, user, false)))
	if w.Code != 400 {
		t.Fatalf("regular create: %d", w.Code)
	}
	id := insertTestRoute(t, h, user)
	segments, _ := json.Marshal(r.Segments)
	if w := patchRouteRequestWithIfMatch(t, h, user, id, raw, `"1"`); w.Code != 409 {
		t.Fatalf("marker injection: %d", w.Code)
	}
	if _, err := routing.NormalizeGPXRoute(&r); err != nil {
		t.Fatal(err)
	}
	points, _ := json.Marshal(r.Waypoints)
	if _, err := pool.Exec(ctx, `UPDATE planned_routes SET geometry=ST_GeomFromGeoJSON($2),segments=$3,waypoints=$4,elevation_profile=$5,total_distance_m=$6,route_schema_version=1 WHERE id=$1`, id, r.GeometryGeoJSON, segments, points, r.ElevationProfile, r.TotalDistanceM); err != nil {
		t.Fatal(err)
	}
	patch := func(version, body string, status int) {
		t.Helper()
		w := patchRouteRequestWithIfMatch(t, h, user, id, []byte(body), version)
		if w.Code != status {
			t.Fatalf("PATCH got %d want %d: %s", w.Code, status, w.Body.String())
		}
	}
	patch("", `{"name":"Rename"}`, 428)
	patch(`"2"`, `{"segments":[]}`, 412)
	patch(`"1"`, `{"segments":[]}`, 409)
	name := strings.Repeat("🌲", 200)
	patch(`"1"`, `{"name":"`+name+`x"}`, 400)
	patch(`"1"`, `{"name":"  `+name+`  "}`, 200)
	got, err := h.DB.GetRoute(ctx, id, user)
	if err != nil || got.Name != name || got.GeometryGeoJSON != r.GeometryGeoJSON || !got.Segments[0].GPXOriginal {
		t.Fatalf("lost original on rename: %v", err)
	}
	fork := `{"name":"` + name + `x","source_route_version":2,"operation_id":"fork-too-long"}`
	if w := performRoutePublicationRequest(t, routePublicationRouter(h), http.MethodPost, "/api/v1/routes/"+id+"/fork", fork, user); w.Code != 400 {
		t.Fatalf("invalid fork name: %d %s", w.Code, w.Body.String())
	}
	copyID, err := h.DB.DuplicateRoute(ctx, id, user)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.DB.DeleteRoute(context.Background(), copyID, user) })
	copied, err := h.DB.GetRoute(ctx, copyID, user)
	if err != nil || !copied.Segments[0].GPXOriginal || copied.GeometryGeoJSON != r.GeometryGeoJSON {
		t.Fatal("copy lost original")
	}
	if copied.Name != strings.Repeat("🌲", 191)+"… (Kopie)" {
		t.Fatalf("unexpected generated name %q", copied.Name)
	}
	split, _ := json.Marshal(splitOriginalPatch(*copied, false))
	if w := patchRouteRequestWithIfMatch(t, h, user, copyID, split, `"1"`); w.Code != 200 {
		t.Fatalf("split copy: %d %s", w.Code, w.Body.String())
	}
	patch(`"2"`, `{"gpx_edit_version":1,"segments":`+strings.Replace(string(segments), `"ele_m":null`, `"ele_m":9`, 1)+`}`, 409)
	r.Segments[0].GPXOriginal = false
	replacement, _ := json.Marshal(r.Segments)
	patch(`"2"`, `{"gpx_edit_version":1,"segments":`+string(replacement)+`}`, 409)
	patch(`"2"`, `{"gpx_edit_version":1,"replace_gpx_original":true,"segments":`+string(replacement)+`}`, 200)
	patch(`"3"`, `{"gpx_edit_version":1,"segments":`+string(segments)+`}`, 409)
}

func TestGPXPlannerProfile(t *testing.T) {
	fields := map[string]json.RawMessage{"enrichment": []byte(`{"enrichment_version":1,"routing_profile":{"profile":"mtb","max_mtb_scale":1}}`)}
	if err := validateGPXFields(fields); err != nil {
		t.Fatal(err)
	}
}

func TestStoredPlannerProfile(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		valid          bool
	}{
		{"new option", `{"profile":"hiking","max_sac_scale":1,"future":true}`, true},
		{"range", `{"profile":"hiking","uphill_cost":300}`, false},
		{"base", `{"profile":"mtb"}`, false},
		{"shape", `{"profile":"hiking","turn_cost":"fast"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(`{"enrichment_version":1,"routing_profile":` + tc.settings + `}`)
			fields := map[string]json.RawMessage{"enrichment": raw, "gpx_edit_version": []byte("1")}
			for _, protected := range []bool{false, true} {
				route := originalRouteFixture()
				if !protected {
					route.Segments = nil
				}
				if err := patchPlannedRoute(&route, fields); (err == nil) != tc.valid {
					t.Errorf("protected %v: %v", protected, err)
				}
			}
		})
	}
}

func TestRenameWithLegacyProfileLimits(t *testing.T) {
	route := originalRouteFixture()
	route.Enrichment = []byte(`{"enrichment_version":1,"routing_profile":{"profile":"hiking","uphill_cost":300}}`)
	fields := map[string]json.RawMessage{
		"name":             []byte(`"Another name"`),
		"gpx_edit_version": []byte("1"),
		"enrichment":       []byte(`{"enrichment_version":1,"routing_profile":{"uphill_cost":300, "profile":"hiking"}}`),
	}
	if err := patchPlannedRoute(&route, fields); err != nil {
		t.Fatal(err)
	}
}

func TestRenameAfterChangingOnlyProfile(t *testing.T) {
	r := originalRouteFixture()
	r.Segments = nil
	r.Enrichment = []byte(`{"routing_profile":{"profile":"hiking","future":1}}`)
	if err := patchPlannedRoute(&r, map[string]json.RawMessage{"profile": []byte(`"mtb"`)}); err != nil {
		t.Fatal(err)
	}
	fields := map[string]json.RawMessage{"name": []byte(`"New name"`), "enrichment": []byte(`{"routing_profile":{"future":1,"profile":"hiking"}}`)}
	if err := patchPlannedRoute(&r, fields); err != nil {
		t.Fatal(err)
	}
	fields["enrichment"] = []byte(`{"routing_profile":{"future":2,"profile":"hiking"}}`)
	if err := patchPlannedRoute(&r, fields); err == nil {
		t.Error("changed settings must match the new profile")
	}
}

func TestGPXRenamePreservesUnknownEnrichment(t *testing.T) {
	r := originalRouteFixture()
	r.Enrichment = []byte(`{"future":true,"enrichment_version":2}`)
	fields := map[string]json.RawMessage{"name": []byte(`"New name"`), "enrichment": []byte(`{"enrichment_version":2, "future":true}`), "gpx_edit_version": []byte("1")}
	if err := patchPlannedRoute(&r, fields); err != nil {
		t.Fatal(err)
	}
	fields["enrichment"] = []byte(`{"enrichment_version":2,"future":false}`)
	if err := patchPlannedRoute(&r, fields); err == nil {
		t.Fatal("changed enrichment was accepted")
	}
}
