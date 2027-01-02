package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestRoutingProfileMatchesSuggestionRequest(t *testing.T) {
	profile := database.RoutingProfile{
		Name:       "MTB",
		Predicates: []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}},
	}

	if routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{SportType: "cycling"}) {
		t.Fatal("expected broad cycling request not to match exact MTB profile")
	}
	if !routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{SportType: "cycling", SubType: new("mountain")}) {
		t.Fatal("expected cycling/mountain request to match MTB profile")
	}
	if routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{SportType: "cycling", SubType: new("road")}) {
		t.Fatal("expected cycling/road request not to match MTB profile")
	}
}

func TestRoutingProfileMatchesSuggestionModifiers(t *testing.T) {
	trueValue := true
	falseValue := false
	profile := database.RoutingProfile{
		Name:            "eBike",
		Predicates:      []sport.Predicate{{Sport: "cycling"}},
		ModifierFilters: sport.ModifierFilters{IsElectric: &trueValue},
	}
	filters := sport.ModifierFilters{IsElectric: &trueValue}

	if !routingProfileMatchesSuggestionRequestWithFilters(profile, RouteSuggestionRequest{
		SportType: "cycling",
		Modifiers: &filters,
	}, sport.ModifierFilters{IsElectric: &trueValue}) {
		t.Fatal("expected matching electric modifier to match")
	}
	if routingProfileMatchesSuggestionRequestWithFilters(profile, RouteSuggestionRequest{
		SportType: "cycling",
		Modifiers: &filters,
	}, sport.ModifierFilters{IsElectric: &falseValue}) {
		t.Fatal("expected nonmatching electric modifier to reject")
	}
}

func TestRoutingProfileMatchesStoredPredicatesAndModifierFilters(t *testing.T) {
	trueValue := true
	falseValue := false
	profile := database.RoutingProfile{
		Name:            "Stored MTB",
		Predicates:      []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}},
		ModifierFilters: sport.ModifierFilters{IsElectric: &trueValue},
	}

	if !routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{
		SportType: "cycling",
		SubType:   new("mountain"),
		Modifiers: &sport.ModifierFilters{IsElectric: &trueValue},
	}) {
		t.Fatal("expected stored cycling/mountain + electric filter to match")
	}
	if routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{
		SportType: "cycling",
		SubType:   new("road"),
		Modifiers: &sport.ModifierFilters{IsElectric: &trueValue},
	}) {
		t.Fatal("expected cycling/road request to reject stored MTB predicate")
	}
	if routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{
		SportType: "cycling",
		Modifiers: &sport.ModifierFilters{IsElectric: &trueValue},
	}) {
		t.Fatal("expected broad cycling request to reject exact stored MTB predicate")
	}
	if routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{
		SportType: "cycling",
		SubType:   new("mountain"),
		Modifiers: &sport.ModifierFilters{IsElectric: &falseValue},
	}) {
		t.Fatal("expected nonmatching stored electric filter to reject")
	}
}

func TestRoutingProfileMatchesStoredFalseModifierWhenRequestOmitsModifiers(t *testing.T) {
	falseValue := false
	profile := database.RoutingProfile{
		Name:            "Acoustic MTB",
		Predicates:      []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}},
		ModifierFilters: sport.ModifierFilters{IsElectric: &falseValue},
	}

	if !routingProfileMatchesSuggestionRequest(profile, RouteSuggestionRequest{
		SportType: "cycling",
		SubType:   new("mountain"),
	}) {
		t.Fatal("expected absent request modifier to mean false and match is_electric=false")
	}
}

func TestBuiltinProfileMatchesSuggestionRequest(t *testing.T) {
	if !builtinProfileMatchesSuggestionRequest("trekking", RouteSuggestionRequest{SportType: "cycling"}) {
		t.Fatal("expected broad cycling route to match trekking")
	}
	if builtinProfileMatchesSuggestionRequest("trekking", RouteSuggestionRequest{SportType: "cycling", SubType: new("mountain")}) {
		t.Fatal("expected cycling/mountain route not to match trekking")
	}
	if !builtinProfileMatchesSuggestionRequest("mtb", RouteSuggestionRequest{SportType: "cycling", SubType: new("mountain")}) {
		t.Fatal("expected cycling/mountain route to match mtb")
	}
	if builtinProfileMatchesSuggestionRequest("mtb", RouteSuggestionRequest{SportType: "cycling"}) {
		t.Fatal("expected broad cycling route not to match exact mtb")
	}
}

func TestSuggestRoutesRejectsUnknownExplicitProfile(t *testing.T) {
	setup := newTestRoutingHandler(t)

	const body = `{"start":[12.10,48.99],"target_distance_m":10000,"sport_type":"hiking","profile":"missing-profile"}`
	w := postSuggestRoutes(setup.Handler, body)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown explicit profile, got %d: %s", w.Code, w.Body.String())
	}
}

// An internal caller hands over the chosen profile itself. A system profile of
// the same name does not take its place, and neither sport nor modifiers are
// let through.
func TestSuggestionProfileUsesTheHandedOverRow(t *testing.T) {
	h := newTestRoutingHandler(t).Handler
	row := func(edit func(*database.RoutingProfile)) *database.RoutingProfile {
		p := &database.RoutingProfile{
			Name: "mtb", BaseProfile: "mtb", Config: []byte(`{"profile":"hiking","path_cost":3}`),
			Predicates: []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}}, ModifierFilters: sport.ModifierFilters{IsElectric: new(true)},
		}
		if edit != nil {
			edit(p)
		}
		return p
	}
	electric := &sport.ModifierFilters{IsElectric: new(true)}
	request := func(profile *database.RoutingProfile) RouteSuggestionRequest {
		return RouteSuggestionRequest{StoredProfile: profile, SportType: "cycling", SubType: new("mountain"), Modifiers: electric}
	}
	cfg, err := h.suggestionProfile(t.Context(), "", request(row(nil)))
	if err != nil || cfg.Profile != "mtb" || cfg.PathCost == nil || *cfg.PathCost != 3 {
		t.Fatalf("profile = %+v, %v", cfg, err)
	}
	costs, base, err := h.suggestionCostConfig(t.Context(), "", request(row(nil)))
	if err != nil || base.Profile != "mtb" {
		t.Fatalf("costs: %q, %v", base.Profile, err)
	}
	shipped, _, err := h.suggestionCostConfig(t.Context(), "", RouteSuggestionRequest{Profile: "mtb", SportType: "cycling", SubType: new("mountain")})
	if err != nil {
		t.Fatal(err)
	}
	const path = uint64(16)
	if own, theirs := costs.EdgeCost(path, 0), shipped.EdgeCost(path, 0); own == theirs {
		t.Errorf("the own cost of a path has no effect: %+v", own)
	}

	for name, req := range map[string]RouteSuggestionRequest{
		"two profiles":  {StoredProfile: row(nil), Profile: "mtb", Modifiers: electric},
		"other sport":   {StoredProfile: row(nil), SportType: "hiking", Modifiers: electric},
		"override":      {StoredProfile: row(nil), SportType: "hiking", Modifiers: electric, ProfileSportOverride: true},
		"other drive":   {StoredProfile: row(nil), SportType: "cycling", SubType: new("mountain")},
		"broken config": request(row(func(p *database.RoutingProfile) { p.Config = []byte(`{"path_cost":"x"}`) })),
	} {
		if got, err := h.suggestionProfile(t.Context(), "", req); err == nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Without a way of the wanted length nothing is suggested. The interface of
// the app reports that as before, an internal caller gets an empty answer.
func TestSuggestRoutesWithoutCandidates(t *testing.T) {
	setup := newTestRoutingHandler(t)
	w := postSuggestRoutes(setup.Handler, `{"start":[12.10,48.99],"target_distance_m":1,"profile":"hiking"}`)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no candidate pool built") {
		t.Errorf("app: %d %s", w.Code, w.Body.String())
	}
	resp, err := setup.Handler.SuggestRoutesForUser(t.Context(), "", RouteSuggestionRequest{Start: [2]float64{12.10, 48.99}, RoundTrip: true, TargetDistanceM: 1, Profile: "hiking"})
	if err != nil || !resp.NoCandidates || len(resp.Suggestions) != 0 {
		t.Errorf("internal caller: %+v, %v", resp, err)
	}
}

func TestSuggestionReportsInvalidSetting(t *testing.T) {
	cfg := routing.ProfileConfig{Profile: "mtb", UphillCost: new(float32(300))}
	_, err := plannerSuggestionProfile(cfg, RouteSuggestionRequest{Profile: "mtb"})
	if err == nil || !strings.Contains(err.Error(), "uphill_cost") || !strings.Contains(err.Error(), "[0, 200]") {
		t.Fatalf("missing field or range: %v", err)
	}
}
