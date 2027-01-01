package tools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geo"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

type isochroneSearch func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error)

func callIsochrone(t *testing.T, ctx context.Context, search isochroneSearch, args string) (agent.ToolRuntimeResult, error) {
	t.Helper()
	reg := NewRegistry()
	RegisterRouteTools(reg)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess(), Isochrone: search}))
	return runtime.Execute(ctx, agent.ToolRuntimeRequest{UserID: "user-1", ToolName: "get_isochrone", Args: json.RawMessage(args)}, nil)
}

func foundBand(ring orb.Ring) isochroneSearch {
	return func(_ context.Context, req routing.IsochroneRequest) (*routing.Isochrone, error) {
		return &routing.Isochrone{Bands: []routing.IsochroneBand{{Minutes: req.Minutes[0], Ring: ring}}}, nil
	}
}

func TestGetIsochroneArguments(t *testing.T) {
	for _, tc := range []struct {
		args     string
		lat, lon float64
		minutes  int
	}{
		{`{"lat":0,"lng":0}`, 0, 0, 30},
		{`{"lat":47.2,"lng":11.4,"time_minutes":1}`, 47.2, 11.4, 1},
		{`{"lat":-47.2,"lng":-180,"time_minutes":180.0}`, -47.2, -180, 180},
		{`{"lat":89.9,"lng":180}`, 89.9, -180, 30},
	} {
		var got []routing.IsochroneRequest
		_, err := callIsochrone(t, t.Context(), func(_ context.Context, req routing.IsochroneRequest) (*routing.Isochrone, error) {
			got = append(got, req)
			return &routing.Isochrone{}, nil
		}, tc.args)
		if err != nil || len(got) != 1 {
			t.Errorf("%s: %d searches, %v", tc.args, len(got), err)
			continue
		}
		if req := got[0]; req.Lat != tc.lat || req.Lon != tc.lon || req.Profile != "hiking" || len(req.Minutes) != 1 || req.Minutes[0] != tc.minutes {
			t.Errorf("%s: searched %+v", tc.args, req)
		}
	}
	for args, hint := range map[string]string{
		`{"lng":11.4}`:                                     "lat is required",
		`{"lat":47.2}`:                                     "lng is required",
		`{"lat":null,"lng":11.4}`:                          "lat must be number",
		`{"lat":90.01,"lng":11.4}`:                         "lat must be at most 90",
		`{"lat":-90.01,"lng":11.4}`:                        "lat must be at least -90",
		`{"lat":47.2,"lng":180.01}`:                        "lng must be at most 180",
		`{"lat":47.2,"lng":-180.01}`:                       "lng must be at least -180",
		`{"lat":90,"lng":0}`:                               "pole is not supported",
		`{"lat":-90,"lng":0}`:                              "pole is not supported",
		`{"lat":47.2,"lng":11.4,"time_minutes":0}`:         "time_minutes must be positive",
		`{"lat":47.2,"lng":11.4,"time_minutes":181}`:       "time_minutes must be at most 180",
		`{"lat":47.2,"lng":11.4,"time_minutes":30.5}`:      "time_minutes must be integer",
		`{"lat":47.2,"lng":11.4,"time_minutes":null}`:      "time_minutes must be integer",
		`{"lat":47.2,"lng":11.4,"profile":"private-ride"}`: "unknown field",
		`{"lat":47.2,"lng":11.4,"confirmed":true}`:         "unknown field",
	} {
		_, err := callIsochrone(t, t.Context(), func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error) {
			t.Errorf("%s: searched", args)
			return &routing.Isochrone{}, nil
		}, args)
		input, ok := errors.AsType[agent.ToolInputError](err)
		if !ok || !strings.Contains(input.Error(), hint) || strings.Contains(input.Error(), "private") {
			t.Errorf("%s: %v, want %q", args, err, hint)
		}
	}
}

func TestGetIsochroneResults(t *testing.T) {
	triangle := orb.Ring{{8, 47}, {8.01, 47}, {8, 47.01}, {8, 47}}
	truncated := func(iso *routing.Isochrone) isochroneSearch {
		iso.Truncated = true
		return func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error) { return iso, nil }
	}
	for _, tc := range []struct {
		name      string
		search    isochroneSearch
		status    string
		truncated bool
		area      any
	}{
		{"area", foundBand(triangle), "ok", false, geo.Area(triangle) / 1e6},
		{"part of an area", truncated(&routing.Isochrone{Bands: []routing.IsochroneBand{{Ring: triangle}}}), "ok", true, geo.Area(triangle) / 1e6},
		{"part without nodes", truncated(&routing.Isochrone{}), "no_area", true, nil},
		{"too few nodes", foundBand(nil), "no_area", false, nil},
		{"line", foundBand(orb.Ring{{8.1, 47.1}, {8.2, 47.2}, {8.3, 47.3}, {8.1, 47.1}}), "no_area", false, nil},
		{"crossing", foundBand(orb.Ring{{0, 0}, {2, 2}, {2, 0}, {0, 1}, {0, 0}}), "not_measurable", false, nil},
	} {
		for _, minutes := range []string{"1", "30", "180"} {
			got, err := callIsochrone(t, t.Context(), tc.search, `{"lat":47,"lng":8,"time_minutes":`+minutes+`}`)
			want := marshalToolResult(map[string]any{
				"profile": "hiking", "time_minutes": json.Number(minutes), "status": tc.status, "truncated": tc.truncated, "area_km2": tc.area,
			})
			if err != nil || got.Outcome != agent.OutcomeSucceeded || got.Summary != want {
				t.Errorf("%s, %s minutes: %+v, %v, want %s", tc.name, minutes, got, err, want)
			}
		}
	}
}

func TestGetIsochroneFailures(t *testing.T) {
	fail := func(err error) isochroneSearch {
		return func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error) { return nil, err }
	}
	const args = `{"lat":47.2,"lng":11.4}`
	for _, search := range []isochroneSearch{nil, fail(routing.ErrNoRouter)} {
		got, err := callIsochrone(t, t.Context(), search, args)
		if _, ok := errors.AsType[FeatureUnavailableError](err); !ok || got.Outcome != agent.OutcomeBlocked || got.ReasonCode != "unavailable" {
			t.Errorf("no graph: %+v, %v", got, err)
		}
	}
	got, err := callIsochrone(t, t.Context(), fail(routing.ErrNoStartNode), args)
	if err != nil || got.Outcome != agent.OutcomeBlocked || got.ReasonCode != "unavailable" || got.Summary != `{"status":"network_unavailable_at_start"}` {
		t.Errorf("no network: %+v, %v", got, err)
	}
	got, err = callIsochrone(t, t.Context(), fail(context.DeadlineExceeded), args)
	if err != nil || got.Outcome != agent.OutcomeFailed || got.ReasonCode != "timeout" {
		t.Errorf("timeout: %+v, %v", got, err)
	}
	for name, search := range map[string]isochroneSearch{
		"internal":        fail(errors.New("internal detail: no graph node within 5km of coordinate")),
		"unusable number": foundBand(orb.Ring{{8, 47}, {math.NaN(), 47}, {8, 48}, {8, 47}}),
	} {
		if got, err := callIsochrone(t, t.Context(), search, args); err == nil || got.Result != nil || got.Outcome == agent.OutcomeBlocked {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	// A cancellation that arrives with the finished search still counts.
	ctx, cancel := context.WithCancel(t.Context())
	got, err = callIsochrone(t, ctx, func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error) {
		cancel()
		return &routing.Isochrone{}, nil
	}, args)
	if err != nil || got.Outcome != agent.OutcomeFailed || got.ReasonCode != "cancelled" {
		t.Errorf("cancelled: %+v, %v", got, err)
	}
}

func TestGetIsochroneNeedsTheFeature(t *testing.T) {
	reg := NewRegistry()
	RegisterRouteTools(reg)
	searches := 0
	gateway := NewGateway(reg, &Deps{
		Access: grantedAccess(),
		Isochrone: func(context.Context, routing.IsochroneRequest) (*routing.Isochrone, error) {
			searches++
			return &routing.Isochrone{}, nil
		},
		CapabilityProvider: func(context.Context) capabilities.Capabilities {
			return capabilities.Capabilities{Features: map[string]capabilities.FeatureState{capabilities.KeyIsochrone: {Configured: true}}}
		},
	})
	if reason := NewAgentToolRuntime(gateway).ToolCatalog(t.Context(), agent.ToolCatalogRequest{UserID: "user-1"}).Unavailable["get_isochrone"]; reason != agent.ToolUnavailableCapabilityUnavailable {
		t.Errorf("listed as %q", reason)
	}
	got, err := NewAgentToolRuntime(gateway).Execute(t.Context(), agent.ToolRuntimeRequest{UserID: "user-1", ToolName: "get_isochrone", Args: json.RawMessage(`{"lat":1,"lng":2}`)}, nil)
	if err == nil || got.Outcome != agent.OutcomeBlocked || searches != 0 {
		t.Errorf("%+v, %v after %d searches", got, err, searches)
	}
}
