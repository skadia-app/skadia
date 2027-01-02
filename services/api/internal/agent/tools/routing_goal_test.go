package tools

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestSuggestRouteGoalSchema(t *testing.T) {
	tool := SuggestRouteGoalTool()
	const call = `{"start":{"lat":48,"lng":11},"profile_key":"x"`
	for _, args := range []string{
		call + `}`,
		call + `,"difficulty":{"max_sac_scale":"T0","max_mtb_scale":0}}`,
		call + `,"difficulty":{"max_sac_scale":-1,"max_mtb_scale":"S0"}}`,
		call + `,"round_trip":true,"difficulty":{"max_sac_scale":"T3","max_mtb_scale":2},"max_variants":5}`,
		call + `,"surface_tendency":"mixed","modifiers":{"is_electric":true},"sport_query":"mtb"}`,
	} {
		if err := ValidateToolArgs(tool, json.RawMessage(args)); err != nil {
			t.Errorf("%s: %v", args, err)
		}
	}
	for args, want := range map[string]string{
		`{"start":{"lat":48,"lng":11}}`:                  "profile_key",
		call + `,"target_duration_min":90}`:              "target_duration_min",
		call + `,"landscape_prefs":{"forest":8}}`:        "landscape_prefs",
		call + `,"end":{"lat":48.1,"lng":11.1}}`:         "end",
		call + `,"avoid_feature_refs":["x"]}`:            "avoid_feature_refs",
		call + `,"difficulty":{"max_via_ferrata":"K3"}}`: "difficulty.max_via_ferrata",
		call + `,"difficulty":{"max_sac_scale":"T7"}}`:   "max_sac_scale",
		call + `,"difficulty":{"max_mtb_scale":-2}}`:     "max_mtb_scale",
		call + `,"max_variants":6}`:                      "max_variants",
		call + `,"target_distance_m":0}`:                 "target_distance_m",
		call + `,"surface_tendency":"synthetic-secret"}`: "surface_tendency",
		call + `,"modifiers":{"synthetic_secret":true}}`: "modifiers",
		call + `,"profile_sport_override":true}`:         "unknown field",
	} {
		if text := inputError(t, ValidateToolArgs(tool, json.RawMessage(args))); !strings.Contains(text, want) || strings.Contains(text, "secret") {
			t.Errorf("%s: %q, want %q", args, text, want)
		}
	}
}

func TestSuggestRouteGoalContradictions(t *testing.T) {
	for args, want := range map[string]string{
		`"round_trip":false`:                                      "plan_route_between",
		`"ascent_tolerance_pct":10`:                               "target_ascent_m",
		`"sport_query":"synthetic sport"`:                         "sport_query",
		`"sport_query":"e-mtb","modifiers":{"is_electric":false}`: "is_electric",
	} {
		log := routeFileLog{}
		_, err := executeSuggestRouteGoal(t.Context(), log.deps(t), "user", json.RawMessage(`{"start":{"lat":48,"lng":11},"profile_key":"x",`+args+`}`))
		if text := inputError(t, err); !strings.Contains(text, want) || len(log.reads) != 0 {
			t.Errorf("%s: %q, read %v", args, text, log.reads)
		}
	}
}

// The search works with exactly the chosen profile, also when another one has
// the same name, and gets every wish of the call.
func TestSuggestRouteGoalPassesTheChosenProfileAndEveryWish(t *testing.T) {
	fx := newProfileFixture(t)
	name := "Synthetic " + uuid.NewString()
	shared := insertSharedRoutingProfile(t, fx.owner, name, "mtb", `{}`)
	own := insertOwnRoutingProfile(t, fx.owner, fx.userID, name, "mtb", `{"forest_bonus":0.9}`, sport.ModifierFilters{IsElectric: new(true)})
	var asked []RouteGoalSuggestionRequest
	fx.deps.RouteGoalSuggester = func(_ context.Context, userID string, req RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		if userID != fx.userID {
			t.Errorf("asked for %s", userID)
		}
		asked = append(asked, req)
		return RouteGoalSuggestionResponse{Variants: []map[string]any{
			{"variant": 1, "distance_m": 14321.4, "distance_target_achieved": false, "ascent_m": 640.2, "ascent_target_achieved": true, "is_fallback": false, "saveable": true, "preview_token": "x"},
			{"variant": 2, "distance_m": 9000.0, "distance_target_achieved": false, "ascent_m": 10.0, "ascent_target_achieved": false, "is_fallback": true, "same_way_back": true},
			{"variant": 3, "distance_m": 8000.0, "distance_target_achieved": false, "ascent_m": 10.0, "ascent_target_achieved": false, "is_fallback": false, "same_way_back": true},
			{"variant": 4, "distance_m": 8000.0, "distance_target_achieved": false, "ascent_m": 10.0, "ascent_target_achieved": false, "is_fallback": true, "same_way_back": false, "overlap_pct": 1.0},
		}, PartialSearch: true}, nil
	}
	suggest := func(args string) map[string]any {
		t.Helper()
		got, err := executeSuggestRouteGoal(fx.ctx(t), fx.deps, fx.userID, json.RawMessage(`{"start":{"lat":48,"lng":11},`+args+`}`))
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return got.(map[string]any)
	}

	got := suggest(`"profile_key":"` + own.ID + `","sport_query":"e-mtb","target_distance_m":20000,"target_ascent_m":600,"difficulty":{"max_mtb_scale":"S1"},"surface_tendency":"mixed","max_variants":2`)
	req := asked[0]
	stored := *req.Profile
	req.Profile = nil
	want := RouteGoalSuggestionRequest{
		StartLat: 48, StartLng: 11, TargetDistanceM: 20000, TargetAscentM: new(600.0), AscentTolerancePct: new(20.0),
		SportType: "cycling", SubType: new("mountain"), SurfaceTendency: "mixed", MaxMtbScale: new(1),
		Modifiers: sport.ModifierFilters{IsElectric: new(true)}, MaxVariants: 2,
	}
	if stored.ID != own.ID || !strings.Contains(string(stored.Config), "forest_bonus") || !reflect.DeepEqual(req, want) {
		t.Errorf("asked with %s for %s, want %s", stored.ID, mustRouteJSON(t, req), mustRouteJSON(t, want))
	}
	applied := got["applied"].(map[string]any)
	if applied["max_mtb_scale"] != 1 || applied["target_ascent_use"] != "rating_and_choice" || applied["target_distance_is_default"] != nil || applied["sub_type"] != "mountain" {
		t.Errorf("applied: %v", applied)
	}
	if got["status"] != "ok" || got["partial_search"] != true || got["saveable"] != false || got["profile_key"] != own.ID || got["count"] != 4 {
		t.Errorf("result: %v", got)
	}
	variants := got["variants"].([]map[string]any)
	if !reflect.DeepEqual(variants[0], map[string]any{"variant": 1, "distance_m": 14321.0, "distance_target_achieved": false, "ascent_m": 640.0, "ascent_target_achieved": true}) {
		t.Errorf("first loop: %v", variants[0])
	}
	for _, back := range variants[1:3] {
		if back["substitute"] != "out_and_back" {
			t.Errorf("the way back on the same way is not named: %v", back)
		}
	}
	// A loop may use every way of its way out and others besides.
	if loop := variants[3]; loop["substitute"] != nil || loop["overlap_pct"] != 1.0 {
		t.Errorf("a loop passes for a way there and back: %v", loop)
	}

	got = suggest(`"profile_key":"` + shared.ID + `"`)
	if asked[1].Profile.ID != shared.ID || asked[1].SportType != "" || asked[1].TargetDistanceM != defaultGoalDistanceM || asked[1].MaxVariants != defaultGoalVariants {
		t.Errorf("defaults: %+v", asked[1])
	}
	applied = got["applied"].(map[string]any)
	if applied["target_distance_is_default"] != true || applied["target_ascent_m"] != nil || applied["sport_type"] != nil {
		t.Errorf("applied by default: %v", applied)
	}
	if _, rated := got["variants"].([]map[string]any)[0]["ascent_target_achieved"]; rated {
		t.Error("the ascent is rated without a target")
	}
	if out := completedRead(SuggestRouteGoalTool(), got); out.Outcome != agent.OutcomeSucceeded {
		t.Errorf("outcome %q", out.Outcome)
	}

	asked = nil
	trails := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic Trails", "mtb", `{"surface_tendency":"trails"}`, sport.ModifierFilters{})
	key := `"profile_key":"` + trails.ID + `"`
	blocked := suggest(key + `,"surface_tendency":"mixed"`)
	if blocked["reason"] != "surface_replaces_own_values" || blocked["next_step"] != "ask_to_omit_surface_tendency_or_choose_another_profile" || len(asked) != 0 {
		t.Errorf("mixed would replace the profile's surface: %v", blocked)
	}
	if retry := suggest(key); retry["status"] != "ok" || len(asked) != 1 || asked[0].Profile == nil || asked[0].Profile.ID != trails.ID || asked[0].SurfaceTendency != "" {
		t.Errorf("omitting the surface should use the chosen profile without an override: %v", retry)
	}
}

// What the search would ignore or override stops the call before the search.
func TestSuggestRouteGoalAsksInsteadOfGuessing(t *testing.T) {
	fx := newProfileFixture(t)
	name := "Synthetic " + uuid.NewString()
	shared := insertSharedRoutingProfile(t, fx.owner, name, "mtb", `{}`)
	own := insertOwnRoutingProfile(t, fx.owner, fx.userID, name, "mtb", `{"path_cost":3,"surface_tendency":"paved"}`, sport.ModifierFilters{})
	electric := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic Electric", "mtb", `{}`, sport.ModifierFilters{IsElectric: new(true)})
	broken := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic Broken", "mtb", `{"forest_bonus":"synthetic-secret"}`, sport.ModifierFilters{})
	for _, tc := range []struct{ name, args, reason, holds string }{
		{"shared name", `"profile_key":"` + name + `"`, "ambiguous_profile", shared.ID},
		{"unknown profile", `"profile_key":"no-such-profile"`, "unknown_profile", ""},
		{"direct profile", `"profile_key":"hiking-mountain"`, "profile_not_for_round_trip", `"candidates":[`},
		{"unreadable profile", `"profile_key":"` + broken.ID + `"`, "profile_not_for_round_trip", ""},
		{"another sport", `"profile_key":"` + own.ID + `","sport_query":"hiking"`, "profile_does_not_fit_the_request", ""},
		{"drive not named", `"profile_key":"` + electric.ID + `"`, "profile_needs_more_detail", `"fields":["is_electric"]`},
		{"drive not named with a sport", `"profile_key":"` + electric.ID + `","sport_query":"mtb"`, "profile_needs_more_detail", `"fields":["is_electric"]`},
		{"other drive", `"profile_key":"` + electric.ID + `","modifiers":{"is_electric":false}`, "profile_does_not_fit_the_request", ""},
		{"limit above the profile", `"profile_key":"` + shared.ID + `","difficulty":{"max_mtb_scale":"S4"}`, "profile_limit_is_stricter", `"profile_limits":{"max_mtb_scale":2}`},
		{"surface against own values", `"profile_key":"` + own.ID + `","surface_tendency":"trails"`, "surface_replaces_own_values", `"fields":["surface_tendency"]`},
	} {
		got, err := executeSuggestRouteGoal(fx.ctx(t), fx.deps, fx.userID, json.RawMessage(`{"start":{"lat":48,"lng":11},`+tc.args+`}`))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		raw := mustRouteJSON(t, got)
		if got.(map[string]any)["reason"] != tc.reason || !strings.Contains(raw, tc.holds) || strings.Contains(raw, "secret") {
			t.Errorf("%s: %s, want %s with %s", tc.name, raw, tc.reason, tc.holds)
		}
		if out := completedRead(SuggestRouteGoalTool(), got); out.Outcome != agent.OutcomeBlocked {
			t.Errorf("%s: outcome %q", tc.name, out.Outcome)
		}
	}
	fx.deps.routeFiles = (&routeFileLog{absent: named("tile_48")}).files()
	got, err := executeSuggestRouteGoal(fx.ctx(t), fx.deps, fx.userID, json.RawMessage(`{"start":{"lat":48.5,"lng":11.5},"profile_key":"`+shared.ID+`"}`))
	if err != nil || got.(map[string]any)["reason"] != "missing_route_graph" {
		t.Errorf("without routing data: %v, %v", got, err)
	}
	fx.deps.RouteGoalSuggester = nil
	got, err = executeSuggestRouteGoal(fx.ctx(t), fx.deps, fx.userID, json.RawMessage(`{"start":{"lat":48.5,"lng":11.5},"profile_key":"`+shared.ID+`"}`))
	if err != nil || got.(map[string]any)["reason"] != "suggestion_unavailable" {
		t.Errorf("without the search: %v, %v", got, err)
	}
}

func TestSuggestRouteGoalSearchFailures(t *testing.T) {
	fx := newProfileFixture(t)
	own := insertOwnRoutingProfile(t, fx.owner, fx.userID, "Synthetic", "mtb", `{}`, sport.ModifierFilters{})
	args := json.RawMessage(`{"start":{"lat":48,"lng":11},"profile_key":"` + own.ID + `"}`)
	failed := errors.New("synthetic failure")
	fx.deps.RouteGoalSuggester = func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		return RouteGoalSuggestionResponse{}, failed
	}
	if got, err := executeSuggestRouteGoal(fx.ctx(t), fx.deps, fx.userID, args); !errors.Is(err, failed) {
		t.Errorf("a failed search: %v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(fx.ctx(t))
	fx.deps.RouteGoalSuggester = func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		cancel()
		return RouteGoalSuggestionResponse{}, nil
	}
	if got, err := executeSuggestRouteGoal(ctx, fx.deps, fx.userID, args); !errors.Is(err, context.Canceled) {
		t.Errorf("a search that was cut off: %v, %v", got, err)
	}
	fx.deps.RouteGoalSuggester = func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		return RouteGoalSuggestionResponse{}, nil
	}
	got, err := executeSuggestRouteGoal(fx.ctx(t), fx.deps, fx.userID, args)
	if err != nil || got.(map[string]any)["count"] != 0 || got.(map[string]any)["status"] != "ok" {
		t.Errorf("nothing found: %v, %v", got, err)
	}
}

// Compare the goal with the inherited or explicitly saved ceiling, including zero.
func TestGoalLimits(t *testing.T) {
	useNativeProfiles(t)
	row := func(base, config string) routingProfile {
		return nativeRoutingProfile(database.RoutingProfile{ID: "x", Name: "x", BaseProfile: base, Config: []byte(config)}, "", true)
	}
	for _, tc := range []struct {
		base, config string
		wanted       goalDifficulty
		fields       []string
	}{
		{"mtb", `{}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(2))}, nil},
		{"mtb", `{}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(3))}, []string{"max_mtb_scale"}},
		{"mtb", `{"max_mtb_scale":0}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(3))}, []string{"max_mtb_scale"}},
		{"mtb", `{}`, goalDifficulty{MaxSacScale: new(difficultyGrade(3))}, []string{"max_sac_scale"}},
		{"gravel", `{}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(1))}, nil},
		{"gravel", `{}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(2))}, []string{"max_mtb_scale"}},
		{"trekking", `{}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(1))}, []string{"max_mtb_scale"}},
		{"trekking", `{"max_mtb_scale":0}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(-1))}, []string{"max_mtb_scale"}},
		{"gravel", `{"max_mtb_scale":-1}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(3))}, nil},
		{"hiking", `{"max_sac_scale":0}`, goalDifficulty{MaxSacScale: new(difficultyGrade(1))}, []string{"max_sac_scale"}},
		{"hiking", `{"max_sac_scale":0}`, goalDifficulty{}, nil},
		{"mtb", `{"max_mtb_scale":4}`, goalDifficulty{MaxMtbScale: new(difficultyGrade(3))}, nil},
		{"hiking", `{"max_sac_scale":1}`, goalDifficulty{MaxSacScale: new(difficultyGrade(2))}, []string{"max_sac_scale"}},
	} {
		cfg, err := row(tc.base, tc.config).config()
		if err != nil {
			t.Fatal(err)
		}
		block, err := limitBlock(cfg, tc.wanted)
		if err != nil {
			t.Fatal(err)
		}
		var fields []string
		if block != nil {
			fields = block.details["fields"].([]string)
		}
		if !slices.Equal(fields, tc.fields) {
			t.Errorf("%s %s with %+v: %v, want %v", tc.base, tc.config, tc.wanted, fields, tc.fields)
		}
	}
}

func TestGoalGradePresence(t *testing.T) {
	var d goalDifficulty
	if err := json.Unmarshal([]byte(`{"max_sac_scale":"T0"}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.MaxMtbScale.limit() != nil || d.MaxSacScale.limit() == nil || *d.MaxSacScale.limit() != 0 {
		t.Errorf("omitted and explicit limits: %+v", d)
	}
}
