package handler

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// newNoDataTestTx opens a transaction with an empty geo_artifacts table; it
// is rolled back after the test.
func newNoDataTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM geo_artifacts`); err != nil {
		t.Fatalf("clear geo_artifacts: %v", err)
	}
	return tx
}

// putNoDataArtifacts records cells of kind in the given state.
func putNoDataArtifacts(t *testing.T, tx pgx.Tx, kind geodata.CellKind, state string, cells ...string) {
	t.Helper()
	arts := make([]geodata.Artifact, len(cells))
	for i, c := range cells {
		arts[i] = geodata.Artifact{Kind: kind, Cell: c, State: state}
	}
	if err := geodata.UpsertArtifacts(context.Background(), tx, arts); err != nil {
		t.Fatalf("upsert artifacts: %v", err)
	}
}

func adoptedAnswer(v bool) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return v, nil }
}

// The tiled router fixture holds tile 48_12 on disk; 47.5/12.1 lies in tile
// 47_12, which is not there, so that waypoint cannot snap.
const (
	noDataTileRoute = `{"from":[48.990,12.100],"to":[47.500,12.100]}`
	noDataTileVia   = `{"from":[48.990,12.100],"via":[[47.500,12.100]],"to":[48.954,12.154]}`
)

func TestRouteCalculateNoData(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		setup   func(t *testing.T, tx pgx.Tx)
		adopted func(context.Context) (bool, error)
		status  string
		wps     []int
	}{
		{
			name: "waypoint tile without a row", body: noDataTileRoute,
			setup: func(t *testing.T, tx pgx.Tx) {
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactPresent, "48_12")
			},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "waypoint tile confirmed empty", body: noDataTileRoute,
			setup: func(t *testing.T, tx pgx.Tx) {
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactPresent, "48_12")
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactEmpty, "47_12")
			},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "waypoint tile failed", body: noDataTileRoute,
			setup: func(t *testing.T, tx pgx.Tx) {
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactPresent, "48_12")
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactFailed, "47_12")
			},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "no tile recorded at all", body: noDataTileRoute,
			setup:  func(*testing.T, pgx.Tx) {},
			status: routeStatusNoData, wps: []int{0, 1},
		},
		{
			name: "via point in a tile without data", body: noDataTileVia,
			setup: func(t *testing.T, tx pgx.Tx) {
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactPresent, "48_12")
			},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "every waypoint tile present: unreachable, not missing data", body: noDataTileRoute,
			setup: func(t *testing.T, tx pgx.Tx) {
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactPresent, "48_12", "47_12")
			},
			status: routeStatusNoRoute,
		},
		{
			name: "other kinds do not count", body: noDataTileRoute,
			setup: func(t *testing.T, tx pgx.Tx) {
				putNoDataArtifacts(t, tx, geodata.KindRoutingTile, geodata.ArtifactPresent, "48_12")
				putNoDataArtifacts(t, tx, geodata.KindCoverageTile, geodata.ArtifactPresent, "47_12")
			},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "before the adoption the router's status stays", body: noDataTileRoute,
			setup:   func(*testing.T, pgx.Tx) {},
			adopted: adoptedAnswer(false),
			status:  routeStatusNoRoute,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := newNoDataTestTx(t)
			tc.setup(t, tx)
			setup := newTestRoutingHandler(t)
			setup.Handler.Geodata = &GeodataHandler{DB: tx, Adopted: tc.adopted}

			f := decodeRouteFailure(t, postRouteCalculate(setup.Handler, tc.body))
			if f.Status != tc.status || !slices.Equal(f.Waypoints, tc.wps) {
				t.Fatalf("failure = %+v, want status %s waypoints %v", f, tc.status, tc.wps)
			}
			if f.Error == "" {
				t.Fatal("failure lost the router's error text")
			}
		})
	}
}

// Waypoints [lat, lon]: 47.5/7.2 lies in segment E5_N45, 47.5/2.3 in E0_N45.
const noDataSegmentRoute = `{"waypoints":[[47.5,7.2],[47.5,2.3]]}`

func TestRouteViabrouterNoData(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		upstream string // BRouter's failure text
		present  []string
		empty    []string
		status   string
		wps      []int
	}{
		{
			name: "missing segment file", body: noDataSegmentRoute,
			upstream: "datafile E0_N45.rd5 not found", present: []string{"E5_N45"},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "segment confirmed empty", body: noDataSegmentRoute,
			upstream: "datafile E0_N45.rd5 not found", present: []string{"E5_N45"}, empty: []string{"E0_N45"},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			name: "both segments missing", body: noDataSegmentRoute,
			upstream: "datafile E5_N45.rd5 not found",
			status:   routeStatusNoData, wps: []int{0, 1},
		},
		{
			name: "middle of three waypoints missing", body: `{"waypoints":[[47.5,7.2],[47.5,2.3],[47.6,7.3]]}`,
			upstream: "datafile E0_N45.rd5 not found", present: []string{"E5_N45"},
			status: routeStatusNoData, wps: []int{1},
		},
		{
			// A point BRouter cannot map inside a segment that is there
			// (e.g. far out at sea) stays no_route; the text is not parsed.
			name: "point not mapped in a present segment", body: `{"waypoints":[[43.3,5.4],[42.0,6.0]]}`,
			upstream: "to-position not mapped in existing datafile", present: []string{"E5_N40"},
			status: routeStatusNoRoute,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := newNoDataTestTx(t)
			putNoDataArtifacts(t, tx, geodata.KindBRouterSegment, geodata.ArtifactPresent, tc.present...)
			putNoDataArtifacts(t, tx, geodata.KindBRouterSegment, geodata.ArtifactEmpty, tc.empty...)
			server := newNoDataBRouterUpstream(t, brouterTextFailure(tc.upstream))
			h := &Handler{
				Config:  &HandlerConfig{DeploymentProfile: "full", BRouterURL: server.URL},
				Geodata: &GeodataHandler{DB: tx},
			}
			w := httptest.NewRecorder()
			h.RouteViabrouter(w, newBRouterProxyTestRequest(tc.body))

			f := decodeRouteFailure(t, w)
			if f.Status != tc.status || !slices.Equal(f.Waypoints, tc.wps) {
				t.Fatalf("failure = %+v, want status %s waypoints %v", f, tc.status, tc.wps)
			}
			if f.Error != tc.upstream {
				t.Fatalf("error = %q, want the router's text %q", f.Error, tc.upstream)
			}
		})
	}
}

func TestRouteViabrouterNoDataBeforeAdoption(t *testing.T) {
	tx := newNoDataTestTx(t)
	server := newNoDataBRouterUpstream(t, brouterTextFailure("datafile E0_N45.rd5 not found"))
	h := &Handler{
		Config:  &HandlerConfig{DeploymentProfile: "full", BRouterURL: server.URL},
		Geodata: &GeodataHandler{DB: tx, Adopted: adoptedAnswer(false)},
	}
	w := httptest.NewRecorder()
	h.RouteViabrouter(w, newBRouterProxyTestRequest(noDataSegmentRoute))
	if f := decodeRouteFailure(t, w); f.Status != routeStatusNoRoute {
		t.Fatalf("status = %q, want no_route", f.Status)
	}
}

// A request BRouter does not answer in time is looked up too: a waypoint in
// a segment without data turns it into no_data, otherwise it stays
// brouter_unavailable.
func TestRouteViabrouterTimeout(t *testing.T) {
	cases := []struct {
		name    string
		present []string
		status  string
		wps     []int
	}{
		{"segment without data", []string{"E5_N45"}, routeStatusNoData, []int{1}},
		{"every segment present", []string{"E5_N45", "E0_N45"}, "brouter_unavailable", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortBRouterTimeout(t)
			tx := newNoDataTestTx(t)
			putNoDataArtifacts(t, tx, geodata.KindBRouterSegment, geodata.ArtifactPresent, tc.present...)
			server := newNoDataBRouterUpstream(t, brouterHang)
			h := &Handler{
				Config:  &HandlerConfig{DeploymentProfile: "full", BRouterURL: server.URL},
				Geodata: &GeodataHandler{DB: tx},
			}
			w := httptest.NewRecorder()
			h.RouteViabrouter(w, newBRouterProxyTestRequest(noDataSegmentRoute))

			f := decodeRouteFailure(t, w)
			if f.Status != tc.status || !slices.Equal(f.Waypoints, tc.wps) {
				t.Fatalf("failure = %+v, want status %s waypoints %v", f, tc.status, tc.wps)
			}
		})
	}
}
