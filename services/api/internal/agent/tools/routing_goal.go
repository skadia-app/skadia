package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const (
	defaultGoalDistanceM   = 10_000
	defaultGoalVariants    = 3
	defaultGoalAscentTolPc = 20
)

type suggestRouteGoalArgs struct {
	Start              routePoint            `json:"start"`
	ProfileKey         string                `json:"profile_key"`
	RoundTrip          *bool                 `json:"round_trip,omitempty"`
	TargetDistanceM    *float64              `json:"target_distance_m,omitempty"`
	TargetAscentM      *float64              `json:"target_ascent_m,omitempty"`
	AscentTolerancePct *float64              `json:"ascent_tolerance_pct,omitempty"`
	SportQuery         string                `json:"sport_query,omitempty"`
	Difficulty         goalDifficulty        `json:"difficulty"`
	SurfaceTendency    string                `json:"surface_tendency,omitempty"`
	Modifiers          sport.ModifierFilters `json:"modifiers"`
	MaxVariants        *int                  `json:"max_variants,omitempty"`
}

type goalDifficulty struct {
	MaxSacScale *difficultyGrade `json:"max_sac_scale"`
	MaxMtbScale *difficultyGrade `json:"max_mtb_scale"`
}

// difficultyGrade is a limit given as "T3", "S2" or the same number. The
// pointer distinguishes an omitted wish from an explicit zero or -1.
type difficultyGrade int

func (g *difficultyGrade) UnmarshalJSON(raw []byte) error {
	text := strings.TrimLeft(strings.Trim(string(raw), `"`), "TS")
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return fmt.Errorf("read difficulty grade: %w", err)
	}
	*g = difficultyGrade(n)
	return nil
}

func (g *difficultyGrade) limit() *int {
	return (*int)(g)
}

func SuggestRouteGoalTool() *Tool {
	return &Tool{
		Name:        "suggest_route_goal",
		Group:       GroupRouting,
		Rights:      rightsIn(agent.ScopePlanning),
		ForeignText: ForeignTextExternal,
		// Service status, place resolution, coverage and profiles come before planning.
		Requires: []string{"get_agent_service_status", "resolve_route_feature", "get_routing_coverage", "list_routing_profiles"},
		Preview:  true,
		Input: InputHelp{Explain: true, Correct: retiredInputs(
			"end", "target_duration_min", "elevation_mode", "preferences", "landscape_prefs",
			"target_feature_refs", "near_feature_refs", "along_feature_refs", "avoid_feature_refs",
			"difficulty.max_via_ferrata", "difficulty.climbing_grade", "difficulty.difficulty_intent",
		)},
		Description: "Suggest round trips from a start point with a chosen routing profile. profile_key is a key from list_routing_profiles suited for round_trip. " +
			"Distance and ascent are wishes: report what each variant achieves. Omit grades to inherit the profile. You may only tighten its limits. Zero means T0 or S0. Difficulty limits only cover ways with a known grade and promise no safety. " +
			"Without a sport_query promise no sport. Suggestions cannot be saved.",
		InputSchema:      json.RawMessage(`{"type":"object","required":["start","profile_key"],"properties":{"start":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"profile_key":{"type":"string","minLength":1},"round_trip":{"type":"boolean","description":"Always true"},"target_distance_m":{"type":"number","minimum":1,"description":"Default 10000"},"target_ascent_m":{"type":"number","minimum":0},"ascent_tolerance_pct":{"type":"number","minimum":0,"description":"Only with target_ascent_m, default 20"},"sport_query":{"type":"string","minLength":1,"description":"Complete name of one sport"},"difficulty":{"type":"object","properties":{"max_sac_scale":{"oneOf":[{"type":"string","enum":["T0","T1","T2","T3","T4","T5","T6"]},{"type":"integer","minimum":-1,"maximum":6}]},"max_mtb_scale":{"oneOf":[{"type":"string","enum":["S0","S1","S2","S3","S4","S5"]},{"type":"integer","minimum":-1,"maximum":5}]}},"additionalProperties":false},"surface_tendency":{"type":"string","enum":["trails","forest_roads","mixed","paved"]},"modifiers":{"type":"object","properties":{"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"}},"additionalProperties":false},"max_variants":{"type":"integer","minimum":1,"maximum":5,"description":"Default 3"}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 30,
		Timeout:          75 * time.Second,
		IsUserOwned:      false,
		ExecuteRead:      executeSuggestRouteGoal,
		RunsAlone:        true,
		RequiredCapabilities: []string{
			capabilities.KeyRouteSuggestion,
		},
	}
}

func executeSuggestRouteGoal(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args suggestRouteGoalArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode suggest_route_goal args: %w", err)
	}
	if args.RoundTrip != nil && !*args.RoundTrip {
		return nil, agent.ToolInputError("only round trips can be suggested; use plan_route_between for a fixed end")
	}
	if args.AscentTolerancePct != nil && args.TargetAscentM == nil {
		return nil, agent.ToolInputError("ascent_tolerance_pct needs target_ascent_m")
	}
	points, err := resolveNamedRoutePoints(ctx, deps, []namedRoutePoint{{field: "start", point: args.Start}})
	if err != nil {
		return nil, err
	}
	wish, err := resolveSportWish(args.SportQuery, args.Modifiers)
	if err != nil {
		return nil, err
	}
	profile, block, err := goalProfile(ctx, deps, userID, points, args, wish)
	if err == nil && block == nil {
		block, err = goalBlock(ctx, deps, points, []routeBBox{pointsFrame(points...)})
	}
	if err != nil {
		return nil, err
	}
	if block != nil {
		return block.result(), nil
	}
	req := goalRequest(points[0], profile, args, wish)
	resp, err := deps.RouteGoalSuggester(ctx, userID, req)
	if err == nil {
		// A search that was cut off says nothing about what there is.
		err = ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return goalResult(points[0], profile, args, req, resp), nil
}

// goalProfile returns the chosen profile if the round trip search can meet the
// request with it. What the search would ignore or override is a question for
// the user, so the search is not asked.
func goalProfile(ctx context.Context, deps *Deps, userID string, points []routeResolverRef, args suggestRouteGoalArgs, wish sportWish) (routingProfile, *routeBlock, error) {
	if block := placePointBlock(points); block != nil {
		return routingProfile{}, block, nil
	}
	if deps == nil || deps.RouteGoalSuggester == nil || !featureAvailable(ctx, deps, capabilities.KeyRouteSuggestion) {
		return routingProfile{}, suggestionUnavailableBlock(), nil
	}
	profiles, err := loadRoutingProfiles(ctx, deps, userID)
	if err != nil {
		return routingProfile{}, nil, err
	}
	profile, block := profiles.choose(args.ProfileKey, profileUseRoundTrip)
	if block == nil {
		block = wishBlock(profiles, profile, wish)
	}
	if block != nil {
		return routingProfile{}, block, nil
	}
	cfg, err := profile.config()
	if err != nil {
		return routingProfile{}, nil, err
	}
	if block, err = limitBlock(cfg, args.Difficulty); err != nil || block != nil {
		return routingProfile{}, block, err
	}
	replaced, err := routing.SurfaceTendencyConflicts(cfg, args.SurfaceTendency)
	if err != nil {
		return routingProfile{}, nil, err
	}
	if len(replaced) > 0 {
		return routingProfile{}, &routeBlock{
			reason: "surface_replaces_own_values", nextStep: "ask_to_omit_surface_tendency_or_choose_another_profile",
			details: map[string]any{"fields": replaced},
		}, nil
	}
	return profile, nil, nil
}

// wishBlock refuses a profile that is not made for the requested sport, or
// that depends on something nobody said.
func wishBlock(profiles routingProfiles, profile routingProfile, wish sportWish) *routeBlock {
	open, ok := wish.fits(profile)
	if ok && len(open) == 0 {
		return nil
	}
	if ok {
		return &routeBlock{reason: "profile_needs_more_detail", nextStep: "ask_the_user", details: map[string]any{"fields": open}}
	}
	block := &routeBlock{reason: "profile_does_not_fit_the_request", nextStep: "ask_for_another_profile_or_sport", details: map[string]any{}}
	var fitting []routingProfile
	for _, p := range profiles.all {
		if _, ok := wish.fits(p); ok && p.suits(profileUseRoundTrip) {
			fitting = append(fitting, p)
		}
	}
	addCandidates(block, fitting)
	return block
}

// limitBlock refuses a limit above the one of the profile: it would lift the
// stricter limit without a word.
func limitBlock(cfg routing.ProfileConfig, wanted goalDifficulty) (*routeBlock, error) {
	complete, err := routing.CompleteProfile(cfg)
	if err != nil {
		return nil, err
	}
	stricter, fields := map[string]any{}, []string{}
	for _, l := range []struct {
		field string
		own   *int
		want  *difficultyGrade
	}{{"max_sac_scale", complete.MaxSacScale, wanted.MaxSacScale}, {"max_mtb_scale", complete.MaxMtbScale, wanted.MaxMtbScale}} {
		if l.want == nil {
			continue
		}
		own := routing.DifficultyLimit(l.own)
		if own >= 0 && (*l.want == -1 || routing.ExceedsDifficulty(own, int(*l.want))) {
			stricter[l.field] = own
			fields = append(fields, l.field)
		}
	}
	if len(fields) == 0 {
		return nil, nil
	}
	return &routeBlock{
		reason: "profile_limit_is_stricter", nextStep: "ask_for_a_lower_limit_or_another_profile",
		details: map[string]any{"fields": fields, "profile_limits": stricter},
	}, nil
}

func goalRequest(start routeResolverRef, profile routingProfile, args suggestRouteGoalArgs, wish sportWish) RouteGoalSuggestionRequest {
	req := RouteGoalSuggestionRequest{
		StartLat: start.Lat, StartLng: start.Lng,
		TargetDistanceM: defaultGoalDistanceM, TargetAscentM: args.TargetAscentM, AscentTolerancePct: args.AscentTolerancePct,
		Profile: profile.row, SurfaceTendency: args.SurfaceTendency,
		MaxSacScale: args.Difficulty.MaxSacScale.limit(), MaxMtbScale: args.Difficulty.MaxMtbScale.limit(),
		Modifiers: wish.modifiers, MaxVariants: defaultGoalVariants,
	}
	if args.TargetDistanceM != nil {
		req.TargetDistanceM = *args.TargetDistanceM
	}
	if args.MaxVariants != nil {
		req.MaxVariants = *args.MaxVariants
	}
	if req.TargetAscentM != nil && req.AscentTolerancePct == nil {
		req.AscentTolerancePct = new(float64(defaultGoalAscentTolPc))
	}
	if wish.tuple != nil {
		req.SportType, req.SubType = wish.tuple.SportType, &wish.tuple.SubType
	}
	return req
}

// goalResult names only what the search used, and what each variant achieves.
func goalResult(start routeResolverRef, profile routingProfile, args suggestRouteGoalArgs, req RouteGoalSuggestionRequest, resp RouteGoalSuggestionResponse) map[string]any {
	applied := map[string]any{"round_trip": true, "target_distance_m": req.TargetDistanceM, "max_variants": req.MaxVariants}
	if args.TargetDistanceM == nil {
		applied["target_distance_is_default"] = true
	}
	if req.TargetAscentM != nil {
		applied["target_ascent_m"], applied["ascent_tolerance_pct"] = *req.TargetAscentM, *req.AscentTolerancePct
		applied["target_ascent_use"] = "rating"
		if req.MaxVariants > 1 {
			applied["target_ascent_use"] = "rating_and_choice"
		}
	}
	if req.SportType != "" {
		applied["sport_type"] = req.SportType
		if *req.SubType != "" {
			applied["sub_type"] = *req.SubType
		}
	}
	if req.Modifiers != (sport.ModifierFilters{}) {
		applied["modifiers"] = req.Modifiers
	}
	if req.SurfaceTendency != "" {
		applied["surface_tendency"] = req.SurfaceTendency
	}
	for field, limit := range map[string]*int{"max_sac_scale": req.MaxSacScale, "max_mtb_scale": req.MaxMtbScale} {
		if limit != nil {
			applied[field] = *limit
		}
	}

	variants := make([]map[string]any, len(resp.Variants))
	for i, variant := range resp.Variants {
		variants[i] = goalVariant(variant, req.TargetAscentM != nil)
	}
	result := map[string]any{
		"status": "ok", "start": routeLegPoint(start),
		"profile_key": profile.key, "profile": profile.label, "base_profile": profile.baseProfile,
		"applied": applied, "variants": variants, "count": len(variants),
		"coverage_data": resp.CoverageAvailable, "saveable": false,
	}
	if resp.PartialSearch {
		result["partial_search"] = true
	}
	return result
}

// goalVariant rates the ascent only against a target, and says when a variant
// is no loop but the same way back.
func goalVariant(variant map[string]any, ascentTarget bool) map[string]any {
	out := make(map[string]any, len(variant)+1)
	if variant["same_way_back"] == true {
		out["substitute"] = "out_and_back"
	}
	for key, value := range variant {
		switch key {
		case "ascent_target_achieved":
			if ascentTarget {
				out[key] = value
			}
		case "is_fallback", "same_way_back", "saveable", "preview_token":
		case "distance_m", "ascent_m", "descent_m":
			out[key] = math.Round(numberValue(value))
		default:
			out[key] = value
		}
	}
	return out
}
