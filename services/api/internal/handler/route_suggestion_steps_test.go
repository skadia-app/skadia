package handler

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func suggestionRequest(change func(*RouteSuggestionRequest)) RouteSuggestionRequest {
	req := RouteSuggestionRequest{Start: [2]float64{12.10, 48.99}, TargetDistanceM: 10000, Profile: "hiking"}
	if change != nil {
		change(&req)
	}
	return req
}

func mustSuggest(t *testing.T, h *Handler, userID string, req RouteSuggestionRequest) RouteSuggestionResponse {
	t.Helper()
	resp, err := h.SuggestRoutesForUser(context.Background(), userID, req)
	if err != nil {
		t.Fatalf("suggest: %v", err)
	}
	if len(resp.Suggestions) == 0 {
		t.Fatal("no suggestions")
	}
	return resp
}

var searchTimes = regexp.MustCompile(`"stats":\{[^}]*\}`)

// comparableSuggestions returns the response as JSON without the times the search took.
func comparableSuggestions(t *testing.T, resp RouteSuggestionResponse) string {
	t.Helper()
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	return searchTimes.ReplaceAllString(string(b), "")
}

func TestSuggestRoutesForUser_RejectedRequests(t *testing.T) {
	missing := routeSuggestionError{Status: http.StatusServiceUnavailable, Title: "Feature Unavailable", Detail: "feature route_suggestion is unavailable: missing_artifacts", Code: "feature_unavailable"}
	badRequest := func(detail string) routeSuggestionError {
		return routeSuggestionError{Status: http.StatusBadRequest, Title: "Bad Request", Detail: detail}
	}
	setup := newTestRoutingHandler(t)
	withoutGraph := &Handler{Config: setup.Handler.Config, Settings: setup.Handler.Settings}
	withoutTiles := &Handler{Config: setup.Handler.Config, Settings: setup.Handler.Settings, GraphManager: &routing.GraphManager{}}

	for name, tc := range map[string]struct {
		h      *Handler
		change func(*RouteSuggestionRequest)
		want   routeSuggestionError
	}{
		"no graph":             {h: withoutGraph, want: missing},
		"no tiles":             {h: withoutTiles, want: missing},
		"longitude of start":   {change: func(r *RouteSuggestionRequest) { r.Start[0] = 180.5 }, want: badRequest("start coordinates out of range")},
		"latitude of start":    {change: func(r *RouteSuggestionRequest) { r.Start[1] = -90.5 }, want: badRequest("start coordinates out of range")},
		"longitude of end":     {change: func(r *RouteSuggestionRequest) { r.End = &[2]float64{-180.5, 0} }, want: badRequest("end coordinates out of range")},
		"latitude of end":      {change: func(r *RouteSuggestionRequest) { r.End = &[2]float64{0, 90.5} }, want: badRequest("end coordinates out of range")},
		"start before end":     {change: func(r *RouteSuggestionRequest) { r.Start[0] = 181; r.End = &[2]float64{0, 91} }, want: badRequest("start coordinates out of range")},
		"surface":              {change: func(r *RouteSuggestionRequest) { r.SurfaceTendency = "sand" }, want: badRequest("surface_tendency must be one of: trails, forest_roads, mixed, paved")},
		"surface before sport": {change: func(r *RouteSuggestionRequest) { r.SurfaceTendency = "sand"; r.Profile = "unknown" }, want: badRequest("surface_tendency must be one of: trails, forest_roads, mixed, paved")},
		"sport":                {change: func(r *RouteSuggestionRequest) { r.SportType = "cycling" }, want: badRequest("profile does not match requested sport tuple")},
		"profile":              {change: func(r *RouteSuggestionRequest) { r.Profile = "unknown" }, want: badRequest("unknown routing profile")},
		"no way near start":    {change: func(r *RouteSuggestionRequest) { r.Start = [2]float64{12.5, 48.5} }, want: routeSuggestionError{Status: http.StatusInternalServerError, Title: "Routing Error", Detail: "reachability query failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := tc.h
			if h == nil {
				h = setup.Handler
			}
			resp, err := h.SuggestRoutesForUser(context.Background(), "", suggestionRequest(tc.change))
			if got, _ := errors.AsType[routeSuggestionError](err); got != tc.want {
				t.Errorf("error = %+v (%v), want %+v", got, err, tc.want)
			}
			if resp.Suggestions != nil {
				t.Errorf("suggestions = %+v, want none", resp.Suggestions)
			}
		})
	}

	// The user can keep a profile that does not fit the sport.
	mustSuggest(t, setup.Handler, "", suggestionRequest(func(r *RouteSuggestionRequest) {
		r.SportType = "cycling"
		r.ProfileSportOverride = true
	}))
}

func TestSuggestRoutesForUser_FirstJunctionBeyondBand(t *testing.T) {
	// The shortest edge in this grid is 1,001 m. Even the nearest
	// junction is beyond the 750 m upper bound and the cost estimate.
	req := suggestionRequest(func(r *RouteSuggestionRequest) {
		r.TargetDistanceM = 1000
		r.RoundTrip = true
		r.ProfileConfig = &routing.ProfileConfig{Profile: r.Profile, PathCost: new(float32(50))}
	})
	resp, err := newTestRoutingHandler(t).Handler.SuggestRoutesForUser(t.Context(), "", req)
	if err != nil || !resp.NoCandidates || resp.PartialSearch || len(resp.Suggestions) != 0 {
		t.Errorf("got %d suggestions, no candidates %t, partial %t, error %v", len(resp.Suggestions), resp.NoCandidates, resp.PartialSearch, err)
	}
}

func TestSuggestRoutesForUser_ExpensivePaths(t *testing.T) {
	// All edges in the grid are paths. At this price the fixed profile
	// estimate cannot even pay for the first kilometre.
	req := suggestionRequest(func(r *RouteSuggestionRequest) {
		r.ProfileConfig = &routing.ProfileConfig{Profile: r.Profile, PathCost: new(float32(50))}
	})
	resp := mustSuggest(t, newTestRoutingHandler(t).Handler, "", req)
	if !slices.ContainsFunc(resp.Suggestions, func(s RouteSuggestion) bool {
		return s.DistanceM >= req.TargetDistanceM/2
	}) {
		t.Fatal("no suggestion made it past half the requested distance")
	}
}

// Missing and exaggerated values are replaced before the search.
func TestSuggestRoutesForUser_NormalizesRequest(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	reference := comparableSuggestions(t, mustSuggest(t, h, "", suggestionRequest(func(r *RouteSuggestionRequest) { r.MaxVariants = new(3) })))
	for name, change := range map[string]func(*RouteSuggestionRequest){
		"default distance":    func(r *RouteSuggestionRequest) { r.TargetDistanceM = 0 },
		"negative distance":   func(r *RouteSuggestionRequest) { r.TargetDistanceM = -5 },
		"default variants":    nil,
		"mapped profile name": func(r *RouteSuggestionRequest) { r.Profile = "hiking-mountain" },
	} {
		if got := comparableSuggestions(t, mustSuggest(t, h, "", suggestionRequest(change))); got != reference {
			t.Errorf("%s: other suggestions than for the plain request", name)
		}
	}
	if got := mustSuggest(t, h, "", suggestionRequest(func(r *RouteSuggestionRequest) { r.MaxVariants = new(0) })).Suggestions; len(got) != 1 || got[0].VariantID != "only" {
		t.Errorf("no variants asked for: %d suggestions, want one", len(got))
	}
	if got := mustSuggest(t, h, "", suggestionRequest(func(r *RouteSuggestionRequest) { r.MaxVariants = new(50) })).Suggestions; len(got) > 5 {
		t.Errorf("50 variants asked for: %d suggestions, want at most 5", len(got))
	}

	prefs := &LandscapePreferences{Forest: -1, Water: 11, Protected: 5, LowNoise: new(float32(10)), LowTraffic: new(float32(100))}
	sac, mtb := 9, -1
	mustSuggest(t, h, "", suggestionRequest(func(r *RouteSuggestionRequest) {
		r.LandscapePrefs, r.MaxSacScale, r.MaxMtbScale = prefs, &sac, &mtb
	}))
	if got := [5]float32{float32(prefs.Forest), float32(prefs.Water), float32(prefs.Protected), *prefs.LowNoise, *prefs.LowTraffic}; got != [5]float32{0, 10, 5, 10, 10} {
		t.Errorf("landscape preferences = %v", got)
	}
	if sac != 9 || mtb != -1 {
		t.Errorf("grades of the caller changed to %d and %d", sac, mtb)
	}
}

func TestSuggestRoutesForUser_Targets(t *testing.T) {
	h := newTestRoutingHandlerWithSlopes(t).Handler
	for name, tc := range map[string]struct {
		ascent, tolerance *float64
		reached           func(ascentM float64) bool
	}{
		"no target":        {reached: func(float64) bool { return true }},
		"target":           {ascent: new(400.0), reached: func(m float64) bool { return math.Abs(m-400) <= 80 }},
		"narrow tolerance": {ascent: new(400.0), tolerance: new(1.0), reached: func(m float64) bool { return math.Abs(m-400) <= 4 }},
		"wide tolerance":   {ascent: new(400.0), tolerance: new(100.0), reached: func(m float64) bool { return m <= 800 }},
	} {
		t.Run(name, func(t *testing.T) {
			resp := mustSuggest(t, h, "", suggestionRequest(func(r *RouteSuggestionRequest) {
				r.TargetAscentM, r.AscentTolerancePct = tc.ascent, tc.tolerance
			}))
			for i, s := range resp.Suggestions {
				if s.Variant != i+1 || s.Profile != "hiking" || s.IsFallback != (s.LoopQuality == string(LoopQualityOutAndBack)) {
					t.Errorf("suggestion %d = variant %d, profile %q, quality %q, fallback %v", i, s.Variant, s.Profile, s.LoopQuality, s.IsFallback)
				}
				if want := math.Abs(s.TotalDistanceM-10000) <= 1500; s.DistanceTargetAchieved != want {
					t.Errorf("%s: %.0f m reach the distance = %v, want %v", s.VariantID, s.TotalDistanceM, s.DistanceTargetAchieved, want)
				}
				if want := tc.reached(s.AscentM); s.AscentTargetAchieved != want {
					t.Errorf("%s: %.0f m of climb reach the target = %v, want %v", s.VariantID, s.AscentM, s.AscentTargetAchieved, want)
				}
			}
		})
	}
}

func TestSuggestRoutesForUser_Metrics(t *testing.T) {
	for name, tc := range map[string]struct {
		setup             func(*testing.T) *testRoutingSetup
		coverage, outdoor string
	}{
		"plain":    {setup: newTestRoutingHandler, coverage: "false", outdoor: "false"},
		"coverage": {setup: newTestRoutingHandlerWithCoverage, coverage: "true", outdoor: "false"},
		"outdoor":  {setup: newTestRoutingHandlerWithOutdoor, coverage: "false", outdoor: "true"},
	} {
		t.Run(name, func(t *testing.T) {
			h := tc.setup(t).Handler
			counters := map[string]prometheus.Counter{
				"coverage true":  routingMetricCoverageAvailable.WithLabelValues("true"),
				"coverage false": routingMetricCoverageAvailable.WithLabelValues("false"),
				"outdoor true":   routingMetricOutdoorCoverageAvailable.WithLabelValues("true"),
				"outdoor false":  routingMetricOutdoorCoverageAvailable.WithLabelValues("false"),
			}
			want := map[string]float64{"coverage " + tc.coverage: 1, "outdoor " + tc.outdoor: 1}
			before := map[string]float64{}
			for _, key := range []string{"high_ascent", "low_ascent", "high_forest", "high_water", "high_protected", "low_traffic_noise", "mtb_technical", "alpine_hiking", "exposed", "low_visibility", "target_distance"} {
				counters[key] = routingMetricDescriptorAssigned.WithLabelValues(key)
			}
			for key, c := range counters {
				before[key] = counterValue(t, c)
			}
			built := counterValue(t, routingMetricCandidatesBuiltTotal.WithLabelValues("ok"))
			resp := mustSuggest(t, h, "", suggestionRequest(nil))
			for _, s := range resp.Suggestions {
				for _, d := range s.Descriptors {
					want[d.Key]++
				}
			}
			for key, c := range counters {
				if got := counterValue(t, c) - before[key]; got != want[key] {
					t.Errorf("%s counted %v times, want %v", key, got, want[key])
				}
			}
			if got := counterValue(t, routingMetricCandidatesBuiltTotal.WithLabelValues("ok")) - built; got < float64(len(resp.Suggestions)) {
				t.Errorf("%v candidates counted for %d suggestions", got, len(resp.Suggestions))
			}
		})
	}
}

func insertHikingProfile(t *testing.T, pool *pgxpool.Pool, owner any, name, base, config string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO routing_profiles (user_id, name, base_profile, sport_types, predicates, config)
		VALUES ($1, $2, $3, '{hiking}', '[{"sport":"hiking"}]', $4)`, owner, name, base, config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM routing_profiles WHERE name = $1`, name)
	})
}

// The settings of a stored profile and those of the request reach the search.
func TestSuggestRoutesForUser_ProfileSettings(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestRoutingHandlerWithOutdoor(t).Handler
	h.DB = &database.DB{Pool: pool}
	userID, suffix := insertTestUser(t, pool), uuid.NewString()
	easy, costly := "easy "+suffix, "costly "+suffix
	insertHikingProfile(t, pool, userID, easy, "hiking", `{"max_sac_scale": 1}`)
	insertHikingProfile(t, pool, userID, costly, "hiking", `{"path_cost": 4}`)

	for name, tc := range map[string]struct {
		change  func(*RouteSuggestionRequest)
		graded  bool    // uses the way with a mountain hiking grade
		avgFlat float64 // of the routes without that way, all on ungraded paths
	}{
		"plain":            {graded: true, avgFlat: 1.05},
		"grade of profile": {change: func(r *RouteSuggestionRequest) { r.Profile = easy }, avgFlat: 1.05},
		"grade of request": {change: func(r *RouteSuggestionRequest) { r.MaxSacScale = new(1) }, avgFlat: 1.05},
		"cost of profile":  {change: func(r *RouteSuggestionRequest) { r.Profile = costly }, graded: true, avgFlat: 4.05},
		"paved ways":       {change: func(r *RouteSuggestionRequest) { r.SurfaceTendency = "paved" }, graded: true, avgFlat: 1.05 + 0.5},
	} {
		t.Run(name, func(t *testing.T) {
			graded := false
			for _, s := range mustSuggest(t, h, userID, suggestionRequest(tc.change)).Suggestions {
				if s.SacRanges != nil {
					graded = true
				} else if math.Abs(s.AvgFlat-tc.avgFlat) > 0.06 {
					t.Errorf("%s: average cost = %v, want %v", s.VariantID, s.AvgFlat, tc.avgFlat)
				}
			}
			if graded != tc.graded {
				t.Errorf("graded way used = %v, want %v", graded, tc.graded)
			}
		})
	}
}

// Own and global profiles can be used by name, those of other users cannot.
func TestSuggestRoutesForUser_StoredProfiles(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestRoutingHandler(t).Handler
	h.DB = &database.DB{Pool: pool}
	ctx := context.Background()
	userID, otherID := insertTestUser(t, pool), insertTestUser(t, pool)
	suffix := uuid.NewString()
	insert := func(owner any, name string) { t.Helper(); insertHikingProfile(t, pool, owner, name, "mtb", "{}") }
	insert(userID, "own "+suffix)
	insert(otherID, "foreign "+suffix)
	insert(nil, "global "+suffix)

	for _, name := range []string{"own " + suffix, "global " + suffix} {
		resp := mustSuggest(t, h, userID, suggestionRequest(func(r *RouteSuggestionRequest) { r.Profile = name; r.SportType = "hiking" }))
		if got := resp.Suggestions[0].Profile; got != "mtb" {
			t.Errorf("%s: profile = %q, want the base profile", name, got)
		}
	}
	for name, tc := range map[string]struct {
		profile, sport, detail string
	}{
		"foreign profile": {"foreign " + suffix, "hiking", "unknown routing profile"},
		"other sport":     {"own " + suffix, "cycling", "profile does not match requested sport tuple"},
	} {
		_, err := h.SuggestRoutesForUser(ctx, userID, suggestionRequest(func(r *RouteSuggestionRequest) { r.Profile = tc.profile; r.SportType = tc.sport }))
		if got, _ := errors.AsType[routeSuggestionError](err); got.Status != http.StatusBadRequest || got.Detail != tc.detail {
			t.Errorf("%s: %+v, want %q", name, got, tc.detail)
		}
	}
	mustSuggest(t, h, userID, suggestionRequest(func(r *RouteSuggestionRequest) {
		r.Profile, r.SportType, r.ProfileSportOverride = "own "+suffix, "cycling", true
	}))
}

// A client that still sends the removed prefer_unknown option gets the answer
// of a request without it, and nothing looks up visited ways.
func TestSuggestRoutes_IgnoresRemovedPreferUnknown(t *testing.T) {
	log := &statementLog{}
	h := newTestRoutingHandler(t).Handler
	h.DB = &database.DB{Pool: tracedTestPool(t, log)}
	answer := func(body string) string {
		t.Helper()
		w := postSuggestRoutes(h, body)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d for %s: %s", w.Code, body, w.Body.String())
		}
		if len(decodeRouteSuggestionResponse(t, w).Suggestions) == 0 {
			t.Fatalf("no suggestions for %s", body)
		}
		return searchTimes.ReplaceAllString(w.Body.String(), "")
	}

	const request = `{"start":[12.10,48.99],"target_distance_m":10000,"profile":"hiking"`
	want := answer(request + `}`)
	for _, value := range []string{"true", "false"} {
		if got := answer(request + `,"prefer_unknown":` + value + `}`); got != want {
			t.Errorf("prefer_unknown=%s: other suggestions than without the option", value)
		}
	}
	if len(log.statements()) == 0 {
		t.Fatal("no statement recorded, the log proves nothing")
	}
	if got := log.containing("heatmap_trail_matches"); len(got) != 0 {
		t.Errorf("visited ways read: %v", got)
	}
}

func setSummitRadius(t *testing.T, h *Handler, userID string, radiusM float64) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.DB.GetEnrichmentSettings(ctx, userID); err != nil { // creates the row
		t.Fatal(err)
	}
	if _, err := h.DB.Pool.Exec(ctx, `UPDATE user_enrichment_settings SET summit_detection_radius_m = $2 WHERE user_id = $1`, userID, radiusM); err != nil {
		t.Fatal(err)
	}
}

// Summits beside a suggested loop count within the radius of the user.
func TestSuggestRoutesForUser_SummitsWithinRadiusOfUser(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestRoutingHandler(t).Handler
	h.DB = &database.DB{Pool: pool}
	defaultUser, nearUser := insertTestUser(t, pool), insertTestUser(t, pool)
	setSummitRadius(t, h, nearUser, 10)
	// About 44 m beside the first way of a loop.
	osmID := insertTestSummitForHandler(t, pool, "Test summit", 48.9855, 12.1006)

	found := func(userID string) (n int) {
		for _, s := range mustSuggest(t, h, userID, suggestionRequest(nil)).Suggestions {
			for _, summit := range s.SummitsPassed {
				if summit.OsmID == osmID {
					n++
				}
			}
		}
		return n
	}
	if found(defaultUser) == 0 {
		t.Error("summit not found within the default radius")
	}
	if n := found(nearUser); n != 0 {
		t.Errorf("summit found %d times outside the radius of the user", n)
	}
	h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{text: "user_enrichment_settings", fail: func(string) bool { return true }})}
	if found(nearUser) == 0 {
		t.Error("unreadable settings: summit not found within the default radius")
	}
}

// A calculated route names the summits within the radius of the user as well.
func TestRouteCalculate_SummitsWithinRadiusOfUser(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestRoutingHandler(t).Handler
	h.DB = &database.DB{Pool: pool}
	osmID := insertTestSummitForHandler(t, pool, "Test summit", 48.9855, 12.1006)
	for name, radius := range map[string]float64{"default radius": 0, "smaller radius": 10} {
		t.Run(name, func(t *testing.T) {
			userID := insertTestUser(t, pool)
			if radius > 0 {
				setSummitRadius(t, h, userID, radius)
			}
			rec := postJSONAsUser(h.RouteCalculate, "/routing/route-internal", userID, map[string]any{
				"from": []float64{48.99, 12.1}, "to": []float64{48.972, 12.1},
			})
			var resp struct {
				Features []struct {
					Properties struct {
						Summits []ResponsePassedSummit `json:"summits_passed"`
					} `json:"properties"`
				} `json:"features"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); rec.Code != http.StatusOK || err != nil || len(resp.Features) == 0 {
				t.Fatalf("route = %d: %v, %s", rec.Code, err, rec.Body.String())
			}
			i := slices.IndexFunc(resp.Features[0].Properties.Summits, func(s ResponsePassedSummit) bool { return s.OsmID == osmID })
			if (i >= 0) != (radius == 0) {
				t.Fatalf("summits = %+v", resp.Features[0].Properties.Summits)
			}
			if i < 0 {
				return
			}
			got := resp.Features[0].Properties.Summits[i]
			if math.Abs(got.DistM-44) > 2 {
				t.Errorf("distance = %v m, want about 44", got.DistM)
			}
			got.DistM = 0
			if want := (ResponsePassedSummit{OsmID: osmID, OsmType: "R", Name: "Test summit", Category: "summit", Lat: 48.9855, Lng: 12.1006}); got != want {
				t.Errorf("summit = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSuggestRoutesForUserColdCapabilities(t *testing.T) {
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	user := uuid.NewString()
	ctx := dbaccount.AsReadOnly(dbaccount.As(t.Context(), user))
	if _, err := h.SuggestRoutesForUser(ctx, user, RouteSuggestionRequest{}); err == nil || pool.Stat().AcquireCount() == 0 {
		t.Fatalf("expected a fresh capability check without a loaded graph: %v", err)
	}
}

func TestSuggestionProfileID(t *testing.T) {
	owner := fusionTestPool(t)
	user, other := insertTestUser(t, owner), insertTestUser(t, owner)
	pool, accounts := strict.Open(t)
	h := newTestRoutingHandler(t).Handler
	h.DB = &database.DB{Pool: pool, Accounts: accounts}
	ctx := dbaccount.As(t.Context(), user)
	p, err := h.DB.CreateRoutingProfile(ctx, user, "mtb", "hiking", routing.DefaultPredicates("hiking"), sport.ModifierFilters{}, []byte(`{"turn_cost":12}`))
	if err != nil {
		t.Fatal(err)
	}
	var req RouteSuggestionRequest
	if err := json.Unmarshal([]byte(`{"profile_id":"`+p.ID+`","sport_type":"hiking"}`), &req); err != nil {
		t.Fatal(err)
	}
	got, err := h.suggestionProfile(ctx, user, req)
	if err != nil || got.Profile != "hiking" || got.TurnCost == nil || *got.TurnCost != 12 {
		t.Errorf("id lookup: %+v, %v", got, err)
	}
	req.ProfileSportOverride = true
	if _, err := h.suggestionProfile(dbaccount.As(t.Context(), other), other, req); err == nil {
		t.Fatal("foreign profile accepted")
	}
}

func TestSuggestedProfileSettings(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	req := suggestionRequest(nil)
	if err := json.Unmarshal([]byte(`{"profile_config":{"profile":"hiking","turn_cost":9},"max_sac_scale":1}`), &req); err != nil {
		t.Fatal(err)
	}
	for _, suggestion := range mustSuggest(t, h, "", req).Suggestions {
		raw, err := json.Marshal(suggestion)
		var result struct {
			Config routing.ProfileConfig `json:"profile_config"`
		}
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Config.TurnCost == nil || *result.Config.TurnCost != 9 || result.Config.MaxSacScale == nil || *result.Config.MaxSacScale != 1 {
			t.Fatalf("suggestion config: %+v", result.Config)
		}
	}
}

func TestLandscapeSliderCosts(t *testing.T) {
	h := &Handler{}
	cases := map[string]graph.RawEnrichment{
		"low_noise":   {NoiseScore: 80},
		"low_traffic": {TrafficClass: 5},
	}
	fields := reflect.TypeFor[LandscapePreferences]()
	for field := range fields.Fields() {
		key := field.Tag.Get("json")
		// The three coverage sliders do not override the routing profile.
		if key == "forest" || key == "water" || key == "protected" {
			continue
		}
		exposure, ok := cases[key]
		if !ok {
			t.Fatalf("missing direction check for %s", key)
		}
		for _, profile := range routing.ValidProfileNames {
			t.Run(profile+"/"+key, func(t *testing.T) {
				var prior float32
				for _, weight := range []int{0, 5, 10} {
					raw, _ := json.Marshal(map[string]int{key: weight})
					req := RouteSuggestionRequest{Profile: profile}
					if err := json.Unmarshal(raw, &req.LandscapePrefs); err != nil {
						t.Fatal(err)
					}
					cfg, p, err := h.suggestionCostConfig(t.Context(), "", req)
					if err != nil {
						t.Fatal(err)
					}
					replay, err := routing.BuildCostConfig(p)
					if err != nil {
						t.Fatal(err)
					}
					cost := func(e graph.RawEnrichment) float32 {
						tags1, tags2 := uint64(graph.HighwayResidential), graph.EncodeEnrichmentTags(&e)
						got := cfg.EdgeCost(tags1, tags2)
						if replay.EdgeCost(tags1, tags2) != got {
							t.Error("setting not preserved")
						}
						return got.Flat
					}
					delta := cost(exposure) - cost(graph.RawEnrichment{})
					if weight == 0 && delta != 0 || weight > 0 && delta <= prior {
						t.Errorf("at %d: preference margin %v after %v", weight, delta, prior)
					}
					prior = delta
				}
			})
		}
	}
}

// Loops stay on land. What the user chose for ferries still counts for the legs
// they add to the loop afterwards.
func TestSuggestionsUseNoFerries(t *testing.T) {
	h := &Handler{}
	ferry := graph.EncodeOSMTags(&graph.RawTags{Highway: "ferry"})
	for _, profile := range routing.ValidProfileNames {
		for _, allow := range []*bool{nil, new(true), new(false)} {
			req := RouteSuggestionRequest{Profile: profile, ProfileSportOverride: true, ProfileConfig: &routing.ProfileConfig{Profile: profile, AllowFerries: allow}}
			cfg, further, err := h.suggestionCostConfig(t.Context(), "", req)
			if err != nil {
				t.Fatal(err)
			}
			if !cfg.EdgeCost(ferry, 0).Blocked() {
				t.Errorf("%s: a loop may use a ferry", profile)
			}
			legs, err := routing.BuildCostConfig(further)
			if err != nil {
				t.Fatal(err)
			}
			if open := !legs.EdgeCost(ferry, 0).Blocked(); open != (allow == nil || *allow) {
				t.Errorf("%s: further legs may use a ferry: %v", profile, open)
			}
		}
	}
}

func TestSuggestionDifficultyExplicitLimits(t *testing.T) {
	h := &Handler{}
	for _, profile := range routing.ValidProfileNames {
		for _, limit := range []int{-1, 0, 1} {
			req := RouteSuggestionRequest{Profile: profile, MaxMtbScale: &limit, MaxSacScale: &limit}
			cfg, p, err := h.suggestionCostConfig(t.Context(), "", req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(p)
			var saved routing.ProfileConfig
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			if saved.MaxMtbScale == nil || *saved.MaxMtbScale != limit || saved.MaxSacScale == nil || *saved.MaxSacScale != limit || routing.ValidateProfileConfig(saved) != nil {
				t.Errorf("%s limit %d: %s", profile, limit, raw)
			}
			for _, tags := range []graph.RawTags{{Highway: "cycleway", SacScale: "hiking"}, {Highway: "cycleway", MtbScale: "1"}} {
				flat := cfg.EdgeCost(graph.EncodeOSMTags(&tags), 0).Flat
				if (flat >= 10_000) != (limit == 0) {
					t.Errorf("%s limit %d for %+v: %v", profile, limit, tags, flat)
				}
			}
		}
	}
}

func TestPathBanSuggestions(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	for _, profile := range []string{"hiking", "trekking"} {
		req := suggestionRequest(nil)
		req.Profile, req.IgnorePathBans, req.ProfileSportOverride = profile, true, true
		for _, s := range mustSuggest(t, h, "", req).Suggestions {
			if m := s.IgnoredPathBansM; (m != nil) != (profile == "trekking") || m != nil && *m != 0 {
				t.Errorf("%s: metres %v", profile, m)
			}
		}
	}
}
