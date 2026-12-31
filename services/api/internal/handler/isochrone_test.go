package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geo"
	"github.com/paulmach/orb/geojson"
	"github.com/paulmach/orb/planar"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

func postIsochrone(t *testing.T, h *Handler, ctx context.Context, userID, body string) (int, IsochroneResponse) {
	t.Helper()
	req := httptest.NewRequestWithContext(context.WithValue(ctx, middleware.UserIDKey, userID), http.MethodPost, "/api/v1/isochrone", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Isochrone(rec, req)
	var resp IsochroneResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, resp
}

func polygonRing(t *testing.T, polygon IsochronePolygon) orb.Ring {
	t.Helper()
	geometry, err := geojson.UnmarshalGeometry(polygon.Geometry)
	if err != nil {
		t.Fatal(err)
	}
	return geometry.Geometry().(orb.Polygon)[0]
}

func TestIsochroneEndpointKeepsItsContract(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	code, resp := postIsochrone(t, h, t.Context(), "user-1", `{"start":[12.10,48.99],"minutes":[180,1,30]}`)
	if code != http.StatusOK || len(resp.Polygons) != 3 || resp.POIs == nil || resp.Truncated {
		t.Fatalf("%d: %+v", code, resp)
	}
	for i, minutes := range []int{1, 30, 180} {
		if resp.Polygons[i].Minutes != minutes {
			t.Errorf("band %d has %d minutes, want %d", i, resp.Polygons[i].Minutes, minutes)
		}
	}
	if string(resp.Polygons[0].Geometry) != "null" {
		t.Errorf("one minute: %s, want no geometry", resp.Polygons[0].Geometry)
	}
	// Longitude comes first in the request and in the response.
	if ring := polygonRing(t, resp.Polygons[2]); !ring.Bound().Contains(orb.Point{12.12, 48.97}) || ring[0] != ring[len(ring)-1] {
		t.Errorf("180 minutes: %v", ring)
	}
	// Half an hour reaches the neighbouring crossing, not the far end of the grid.
	half := polygonRing(t, resp.Polygons[1])
	if !planar.RingContains(half, orb.Point{12.11, 48.985}) || planar.RingContains(half, orb.Point{12.145, 48.958}) {
		t.Errorf("30 minutes: %v", half)
	}
	for body, want := range map[string]int{
		`{"start":[12.10,48.99],"minutes":[]}`:                       http.StatusBadRequest,
		`{"start":[181,48.99],"minutes":[30]}`:                       http.StatusBadRequest,
		`{"start":[12.10,48.99],"minutes":[30],"profile":"unknown"}`: http.StatusBadRequest,
		`{"start":[50,10],"minutes":[30]}`:                           http.StatusServiceUnavailable,
		`{"start":[180,90],"minutes":[30]}`:                          http.StatusServiceUnavailable,
		`{"start":[12.10,48.99],"minutes":[200],"profile":"mtb"}`:    http.StatusOK,
	} {
		if code, _ := postIsochrone(t, h, t.Context(), "user-1", body); code != want {
			t.Errorf("%s: %d, want %d", body, code, want)
		}
	}
	h.GraphManager = &routing.GraphManager{}
	if code, _ := postIsochrone(t, h, t.Context(), "user-1", `{"start":[12.10,48.99],"minutes":[30],"profile":"unknown"}`); code != http.StatusServiceUnavailable {
		t.Errorf("without a graph: %d", code)
	}
}

// Both outputs describe one and the same outline.
func TestIsochronePolygonsShowTheMeasuredOutline(t *testing.T) {
	iso, err := newTestRoutingHandler(t).Handler.GraphManager.Isochrone(t.Context(), routing.IsochroneRequest{
		Lat: 48.99, Lon: 12.10, Profile: "hiking", Minutes: []int{1, 30, 180},
	})
	if err != nil {
		t.Fatal(err)
	}
	polygons, _ := isochronePolygons(iso.Bands)
	for i, polygon := range polygons {
		band := iso.Bands[len(iso.Bands)-1-i]
		km2, state, err := band.MeasureArea()
		if err != nil || polygon.Minutes != band.Minutes {
			t.Fatalf("%d minutes: %v", polygon.Minutes, err)
		}
		if string(polygon.Geometry) == "null" {
			if state != routing.RingNoArea {
				t.Errorf("%d minutes: %v without a geometry", polygon.Minutes, state)
			}
			continue
		}
		if want := geo.Area(polygonRing(t, polygon)) / 1e6; state != routing.RingMeasured || math.Abs(km2-want) > 1e-9 {
			t.Errorf("%d minutes: state %v, %v km², the map shows %v", polygon.Minutes, state, km2, want)
		}
	}
	if string(polygons[1].Geometry) == "null" || string(polygons[2].Geometry) == "null" {
		t.Error("no outline for 30 or 180 minutes")
	}
}

func TestIsochronePolygonsWithoutGeometry(t *testing.T) {
	outline := orb.Ring{{0, 0}, {1, 0}, {1, 1}, {0, 0}}
	broken := orb.Ring{{0, 0}, {math.NaN(), 0}, {1, 1}, {0, 0}}
	polygons, outer := isochronePolygons([]routing.IsochroneBand{{Minutes: 60, Ring: broken, Err: routing.ErrInvalidBand}, {Minutes: 30, Ring: outline}, {Minutes: 1}})
	if len(polygons) != 3 || string(polygons[0].Geometry) != "null" || string(polygons[1].Geometry) == "null" || string(polygons[2].Geometry) != "null" || outer != nil {
		t.Errorf("%+v with %v", polygons, outer)
	}
	if polygons, outer := isochronePolygons(nil); polygons == nil || len(polygons) != 0 || outer != nil {
		t.Errorf("no bands: %v with %v", polygons, outer)
	}
}

func TestPOIUsesDisplayedBand(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	pool, accounts := strict.Open(t)
	h.DB = &database.DB{Pool: pool, Accounts: accounts}
	fixture := testdb.Open(t)
	exec := func(ctx context.Context, sql string, args ...any) {
		if _, err := fixture.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const inside, outside = 9820001, 9820002
	exec(t.Context(), `INSERT INTO osm_pois (osm_id, osm_type, name, category, type, geom) VALUES
		($1,'N','Aster Hut','isochrone_test','tourism',ST_SetSRID(ST_Point(12.12,48.975),4326)),
		($2,'N','Briar Hut','isochrone_test','tourism',ST_SetSRID(ST_Point(13.5,48.5),4326))`, inside, outside)
	t.Cleanup(func() { exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id IN ($1,$2)`, inside, outside) })

	userID := uuid.NewString()
	code, resp := postIsochrone(t, h, dbaccount.As(t.Context(), userID), userID, `{"start":[12.10,48.99],"minutes":[300,60],"poi_types":["isochrone_test"]}`)
	if code != http.StatusOK || len(resp.Polygons) != 2 {
		t.Fatalf("%d: %+v", code, resp)
	}
	if !planar.RingContains(polygonRing(t, resp.Polygons[1]), orb.Point{12.12, 48.975}) {
		t.Fatalf("the place is not in the longest band: %s", resp.Polygons[1].Geometry)
	}
	if len(resp.POIs) != 1 || resp.POIs[0].OsmID != inside || resp.POIs[0].Minutes <= 0 || resp.POIs[0].Minutes > 300 {
		t.Errorf("places: %+v", resp.POIs)
	}
}
