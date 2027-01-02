package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// noQueryDB is a geodata.DB that fails the test on any use: the routing data
// lookup must not touch the database on these paths.
type noQueryDB struct{ t *testing.T }

var errNoQuery = errors.New("unexpected database access")

func (d noQueryDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	d.t.Error("unexpected Exec")
	return pgconn.CommandTag{}, errNoQuery
}

func (d noQueryDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.t.Error("unexpected Query")
	return nil, errNoQuery
}

func (d noQueryDB) QueryRow(context.Context, string, ...any) pgx.Row {
	d.t.Error("unexpected QueryRow")
	return noQueryRow{}
}

func (d noQueryDB) Begin(context.Context) (pgx.Tx, error) {
	d.t.Error("unexpected Begin")
	return nil, errNoQuery
}

type noQueryRow struct{}

func (noQueryRow) Scan(...any) error { return errNoQuery }

// newNoDataBRouterUpstream serves the capability probe and answers every
// route request with route.
func newNoDataBRouterUpstream(t *testing.T, route http.HandlerFunc) *httptest.Server {
	t.Helper()
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/brouter" || r.URL.Query().Get("lonlats") == "0,0|0.001,0.001" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[]}`))
			return
		}
		route(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// brouterTextFailure answers like BRouter does for a failed route: 400 with
// one text line.
func brouterTextFailure(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(text))
	}
}

// brouterHang answers no route request until the client gives up.
func brouterHang(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

// shortBRouterTimeout shortens the BRouter request timeout for one test.
func shortBRouterTimeout(t *testing.T) {
	t.Helper()
	prev := brouterRequestTimeout
	brouterRequestTimeout = 300 * time.Millisecond
	t.Cleanup(func() { brouterRequestTimeout = prev })
}

func decodeRouteFailure(t *testing.T, w *httptest.ResponseRecorder) routeFailure {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode body %s: %v", w.Body.String(), err)
	}
	if _, ok := raw["features"]; ok {
		t.Fatalf("got a route, want a failure: %s", w.Body.String())
	}
	var f routeFailure
	if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil {
		t.Fatalf("decode failure %s: %v", w.Body.String(), err)
	}
	if f.Status != routeStatusNoData {
		if _, ok := raw["waypoints"]; ok {
			t.Fatalf("status %s carries waypoints: %s", f.Status, w.Body.String())
		}
	}
	return f
}

func TestPointsWithoutData(t *testing.T) {
	rows := map[string]geodata.Artifact{
		"48_12": {State: geodata.ArtifactPresent},
		"47_12": {State: geodata.ArtifactEmpty},
		"46_12": {State: geodata.ArtifactFailed},
	}
	cells := []string{"48_12", "47_12", "46_12", "45_12", "", "48_12"}
	got := pointsWithoutData(cells, rows)
	if want := []int{1, 2, 3}; !slices.Equal(got, want) {
		t.Fatalf("missing = %v, want %v (empty and failed count as without data, a point without a cell is skipped)", got, want)
	}
}

func TestRoutePointCells(t *testing.T) {
	points := []routePoint{
		{Lat: 47.5, Lon: 7.2}, {Lat: 47.6, Lon: 9.9}, {Lat: 47.5, Lon: 2.3}, {Lat: 91, Lon: 0},
	}
	cells, ids := routePointCells(geodata.KindBRouterSegment, points)
	if want := []string{"E5_N45", "E5_N45", "E0_N45", ""}; !slices.Equal(cells, want) {
		t.Fatalf("cells = %v, want %v", cells, want)
	}
	if want := []string{"E5_N45", "E0_N45"}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestWaypointsWithoutRoutingDataCannotTell(t *testing.T) {
	points := []routePoint{{Lat: 47.5, Lon: 2.3}}
	t.Run("no geodata subsystem", func(t *testing.T) {
		h := &Handler{}
		if got := h.waypointsWithoutRoutingData(context.Background(), geodata.KindRoutingTile, points); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})
	t.Run("not adopted: geo_artifacts is not read", func(t *testing.T) {
		h := &Handler{Geodata: &GeodataHandler{
			DB:      noQueryDB{t},
			Adopted: func(context.Context) (bool, error) { return false, nil },
		}}
		if got := h.waypointsWithoutRoutingData(context.Background(), geodata.KindRoutingTile, points); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})
	t.Run("adoption unreadable", func(t *testing.T) {
		h := &Handler{Geodata: &GeodataHandler{
			DB:      noQueryDB{t},
			Adopted: func(context.Context) (bool, error) { return false, errors.New("db down") },
		}}
		if got := h.waypointsWithoutRoutingData(context.Background(), geodata.KindRoutingTile, points); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})
}

// A route that succeeds never looks up routing data.
func TestRouteCalculateSuccessDoesNotLookUpRoutingData(t *testing.T) {
	setup := newTestRoutingHandler(t)
	setup.Handler.Geodata = &GeodataHandler{DB: noQueryDB{t}}

	w := postRouteCalculate(setup.Handler, `{"from":[48.990,12.100],"to":[48.954,12.154]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", w.Code, w.Body.String())
	}
	var fc struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &fc); err != nil || fc.Type != "FeatureCollection" {
		t.Fatalf("want a FeatureCollection, got %s (%v)", w.Body.String(), err)
	}
}

func TestRouteViabrouterSuccessDoesNotLookUpRoutingData(t *testing.T) {
	server := newNoDataBRouterUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.geo+json")
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[]}`))
	})
	h := &Handler{
		Config:  &HandlerConfig{DeploymentProfile: "full", BRouterURL: server.URL},
		Geodata: &GeodataHandler{DB: noQueryDB{t}},
	}
	w := httptest.NewRecorder()
	h.RouteViabrouter(w, newBRouterProxyTestRequest(`{"waypoints":[[47.5,7.2],[47.6,7.3]]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", w.Code, w.Body.String())
	}
	var fc struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &fc); err != nil || fc.Type != "FeatureCollection" {
		t.Fatalf("want a FeatureCollection, got %s (%v)", w.Body.String(), err)
	}
}

// A broken connection to BRouter (not a timeout) reports the outage without
// a lookup, even when the request names cells without data.
func TestRouteViabrouterConnectionFailureStaysUnavailable(t *testing.T) {
	server := newNoDataBRouterUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer cannot hijack")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	h := &Handler{
		Config:  &HandlerConfig{DeploymentProfile: "full", BRouterURL: server.URL},
		Geodata: &GeodataHandler{DB: noQueryDB{t}},
	}
	w := httptest.NewRecorder()
	h.RouteViabrouter(w, newBRouterProxyTestRequest(`{"waypoints":[[47.5,7.2],[47.5,2.3]]}`))
	if f := decodeRouteFailure(t, w); f.Status != "brouter_unavailable" {
		t.Fatalf("status = %q, want brouter_unavailable", f.Status)
	}
}

// Without a geodata subsystem the router's own status stays.
func TestRouteViabrouterFailureWithoutGeodataStaysNoRoute(t *testing.T) {
	server := newNoDataBRouterUpstream(t, brouterTextFailure("datafile E0_N45.rd5 not found"))
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "full", BRouterURL: server.URL}}
	w := httptest.NewRecorder()
	h.RouteViabrouter(w, newBRouterProxyTestRequest(`{"waypoints":[[47.5,7.2],[47.5,2.3]]}`))
	f := decodeRouteFailure(t, w)
	if f.Status != routeStatusNoRoute || f.Error != "datafile E0_N45.rd5 not found" {
		t.Fatalf("failure = %+v, want no_route with the router's text", f)
	}
}

func TestPathBanRequest(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	for _, tc := range []struct {
		fields  string
		enabled bool
	}{
		{`"ignore_path_bans":true`, true},
		{`"config":{"uphill_cost":7},"ignore_path_bans":true`, true},
		{`"config":{"profile":"trekking","ignore_path_bans":true}`, false},
		{`"config":{"profile":"hiking"},"ignore_path_bans":true`, false},
		{`"config":{"profile":"trekking"},"ignore_path_bans":true`, true},
	} {
		w := postRouteCalculate(h, `{"from":[48.990,12.100],"to":[48.954,12.154],`+tc.fields+`}`)
		var fc struct {
			Features []struct {
				Properties struct {
					Metres *float64 `json:"ignored_path_bans_m"`
				} `json:"properties"`
			} `json:"features"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &fc); err != nil || len(fc.Features) != 1 {
			t.Fatalf("invalid result %d: %v", w.Code, err)
		}
		if m := fc.Features[0].Properties.Metres; (m != nil) != tc.enabled || m != nil && *m != 0 {
			t.Errorf("%s: metres %v", tc.fields, m)
		}
	}
}
