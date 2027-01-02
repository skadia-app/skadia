package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// LandscapePreferences holds per-dimension landscape preference weights (0–10).
type LandscapePreferences struct {
	Forest     int      `json:"forest"`      // 0-10
	Water      int      `json:"water"`       // 0-10 (uses RiverProximity including lakes)
	Protected  int      `json:"protected"`   // 0-10
	LowNoise   *float32 `json:"low_noise"`   // 0-10
	LowTraffic *float32 `json:"low_traffic"` // 0-10
}

// profileMap maps incoming profile names to BadRouter profile names.
// BadRouter knows: hiking, mtb, gravel, trekking, road.
var profileMap = map[string]string{
	"hiking":          "hiking",
	"hiking-mountain": "hiking",
	"trekking":        "trekking",
	"mtb":             "mtb",
	"gravel":          "gravel",
	"road":            "road",
	"fastbike":        "road",
}

func routingProfileMatchesSuggestionRequest(profile database.RoutingProfile, req RouteSuggestionRequest) bool {
	return routingProfileMatchesSuggestionRequestWithFilters(profile, req, profile.ModifierFilters)
}

func routingProfileMatchesSuggestionRequestWithFilters(profile database.RoutingProfile, req RouteSuggestionRequest, filters sport.ModifierFilters) bool {
	preds, err := profile.SportPredicates()
	if err != nil {
		return false
	}
	if !predicatesMatchSuggestionRequest(preds, req) {
		return false
	}

	state := sport.ActivityModifierState{}
	if req.Modifiers != nil {
		state.IsElectric = boolPtrValue(req.Modifiers.IsElectric)
		state.IsIndoor = boolPtrValue(req.Modifiers.IsIndoor)
		state.IsVirtual = boolPtrValue(req.Modifiers.IsVirtual)
		state.IsCommute = boolPtrValue(req.Modifiers.IsCommute)
	}
	return sport.ModifiersMatch(filters, state)
}

func builtinProfileMatchesSuggestionRequest(profileName string, req RouteSuggestionRequest) bool {
	preds := routing.DefaultPredicates(profileName)
	if len(preds) == 0 {
		return true
	}
	return predicatesMatchSuggestionRequest(preds, req)
}

func predicatesMatchSuggestionRequest(preds []sport.Predicate, req RouteSuggestionRequest) bool {
	if req.SportType == "" {
		return true
	}

	requestSubType := ""
	if req.SubType != nil {
		requestSubType = *req.SubType
	}
	tuple, _, err := sport.NormalizeSportTuple(req.SportType, requestSubType)
	if err != nil {
		return false
	}
	return sport.PredicatesMatch(preds, tuple.SportType, &tuple.SubType)
}

func boolPtrValue(v *bool) bool {
	return v != nil && *v
}

// RouteSuggestionRequest is the request body for POST /api/v1/routes/suggest.
type RouteSuggestionRequest struct {
	IgnorePathBans bool `json:"ignore_path_bans,omitempty"`
	// Start is [longitude, latitude] of the starting point.
	Start [2]float64 `json:"start"`
	// End is an optional fixed end point. If omitted the route returns to Start (round-trip).
	End *[2]float64 `json:"end,omitempty"`
	// RoundTrip indicates the route should return to Start. Ignored when End is set.
	RoundTrip bool `json:"round_trip"`
	// DirectionPoint is an optional point the suggested route should trend toward.
	DirectionPoint *[2]float64 `json:"direction_point,omitempty"`
	// TargetDistanceM is the desired total route length in metres.
	TargetDistanceM float64 `json:"target_distance_m"`
	// SportType is the FIT sport type (e.g. "hiking", "cycling").
	SportType string `json:"sport_type"`
	// SubType is the optional canonical FIT sport subtype.
	SubType *string `json:"sub_type,omitempty"`
	// Modifiers optionally constrain profile matching by activity flags.
	Modifiers *sport.ModifierFilters `json:"modifiers,omitempty"`
	// Profile is the routing profile (e.g. "hiking", "mtb", "gravel") or a custom profile name.
	Profile string `json:"profile"`
	// Choose a visible catalogue row by ID, or use the planner values with their base key.
	ProfileID     string                 `json:"profile_id,omitempty"`
	ProfileConfig *routing.ProfileConfig `json:"profile_config,omitempty"`
	// StoredProfile is the chosen profile of an internal caller, in place of
	// Profile: a name can stand for several profiles.
	StoredProfile *database.RoutingProfile `json:"-"`
	// ProfileSportOverride bypasses profile-vs-sport tuple matching after an explicit frontend warning.
	ProfileSportOverride bool `json:"profile_sport_override"`
	// LandscapePrefs holds per-dimension landscape preference weights (0–10).
	LandscapePrefs *LandscapePreferences `json:"landscape_prefs,omitempty"`
	// SurfaceTendency selects a surface-type preset: "trails", "forest_roads", "paved", or "mixed".
	SurfaceTendency string `json:"surface_tendency,omitempty"`
	// MaxSacScale overrides the profile's SAC difficulty limit (0–6, -1 removes the limit).
	MaxSacScale *int `json:"max_sac_scale,omitempty"`
	// MaxMtbScale overrides the profile's MTB difficulty limit (0–5, -1 removes the limit).
	MaxMtbScale *int `json:"max_mtb_scale,omitempty"`
	// Ascent targeting
	TargetAscentM      *float64 `json:"target_ascent_m,omitempty"`
	AscentTolerancePct *float64 `json:"ascent_tolerance_pct,omitempty"`
	// Variant control
	MaxVariants *int `json:"max_variants,omitempty"`
}

// RouteSuggestion is a single suggested route variant returned by SuggestRoutes.
type RouteSuggestion struct {
	IgnoredPathBansM *float64              `json:"ignored_path_bans_m,omitempty"`
	Variant          int                   `json:"variant"`
	Profile          string                `json:"profile"`
	ProfileID        string                `json:"profile_id,omitempty"`
	ProfileConfig    routing.ProfileConfig `json:"profile_config"`
	ViaPoint         [2]float64            `json:"via_point"`

	VariantID       string `json:"variant_id"`
	VariantLabelKey string `json:"variant_label_key"`

	// DistanceM is the length of the line on ways. TotalDistanceM is the length of
	// the elevation profile with the approach, which DistanceTargetAchieved uses.
	DistanceM      float64 `json:"distance_m"`
	TotalDistanceM float64 `json:"total_distance_m"`
	AscentM        float64 `json:"ascent_m"`
	DescentM       float64 `json:"descent_m"`
	AvgFlat        float64 `json:"avg_flat"`

	LoopQuality string  `json:"loop_quality"`
	OverlapPct  float64 `json:"overlap_pct"`

	DistanceTargetAchieved bool `json:"distance_target_achieved"`
	AscentTargetAchieved   bool `json:"ascent_target_achieved"`

	GeoJSON    json.RawMessage `json:"geojson"`
	IsFallback bool            `json:"is_fallback"`
	// SameWayBack says that the line returns on its own way out. OverlapPct
	// cannot tell: it is also 1 when a loop uses every way of one leg on the
	// other leg and others besides.
	SameWayBack bool `json:"-"`

	// Descriptors are dynamic variant labels (e.g. "more forest", "less ascent").
	// Always present as an array (may be empty); never null.
	Descriptors []VariantDescriptor `json:"variant_descriptors"`

	// Route aggregates (0.0–1.0). Propagated from RouteCandidate.MergedForestPct
	// and MergedProtectedArea (computed during coverage scoring).
	ForestPct    float32 `json:"forest_pct"`
	ProtectedPct float32 `json:"protected_pct"`

	// Range-based highlights per variant. omitempty because data may be absent
	// for e.g. approach-only routes. Coord indices reference GeoJSON.features[0]
	// .geometry.coordinates within the same suggestion.
	ForestRanges    []CoordRange            `json:"forest_ranges,omitempty"`
	ProtectedRanges []CoordRange            `json:"protected_ranges,omitempty"`
	SacRanges       map[string][]CoordRange `json:"sac_ranges,omitempty"`
	MtbRanges       map[string][]CoordRange `json:"mtb_ranges,omitempty"`
	// Via-Ferrata — keys "K1".."K6".
	// VfUnknownRanges: K?-Ranges (highway=via_ferrata AND scale=NULL), Invariant I9.
	VfRanges        map[string][]CoordRange `json:"vf_ranges,omitempty"`
	VfUnknownRanges []CoordRange            `json:"vf_unknown_ranges,omitempty"`

	// Summits and passes passed within the user-configured radius.
	// Uses handler-internal DTO (ResponsePassedSummit) to avoid leaking DB types.
	SummitsPassed []ResponsePassedSummit `json:"summits_passed,omitempty"`

	// ElevationProfile is the authoritative top-level profile for the suggestion
	// (Spec §6.4 "key always present"). The same data is also exposed per-feature
	// in geojson.properties.elevation_profile for per-segment consumers. Both
	// paths intentionally carry the same data — frontend should prefer the
	// top-level field for the combined chart, per-feature for segment editing.
	// nil when no DEM data is available for the route.
	ElevationProfile *[]routing.ElevationPoint `json:"elevation_profile"`
}

// RouteSuggestionResponse is the JSON response for POST /api/v1/routes/suggest.
type RouteSuggestionResponse struct {
	Suggestions       []RouteSuggestion `json:"suggestions"`
	CoverageAvailable bool              `json:"coverage_available"`
	PartialSearch     bool              `json:"partial_search"`
	// NoCandidates says that no way within reach is of the length for a loop.
	NoCandidates bool `json:"-"`
}

type routeSuggestionError struct {
	Status int
	Title  string
	Detail string
	Code   string
}

func (e routeSuggestionError) Error() string {
	return e.Detail
}

// SuggestRoutes generates round-trip route suggestions starting from the given
// point. The algorithm:
//
//  1. Build a CostConfig for the requested BadRouter profile.
//  2. Use FindRoundTripNodes to estimate the search budget from the first
//     active path reaching half the requested distance within the band.
//  3. Filter by distance band and select candidates via BuildCandidatePool + PickDiverseIndices.
//  4. For each variant, build a round-trip with quality gate in parallel.
//  5. Classify loop quality and compute overlap.
//  6. Lead the selected loops from the start and return enriched suggestions.
//
// If the tiled graph is not loaded, the endpoint returns 503.
//
// POST /api/v1/routes/suggest
func (h *Handler) SuggestRoutes(w http.ResponseWriter, r *http.Request) {
	suggestStart := time.Now()
	defer func() {
		routing.SuggestRoutesDuration.WithLabelValues("total").Observe(time.Since(suggestStart).Seconds())
	}()

	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[RouteSuggestionRequest](w, r)
	if !ok {
		return
	}

	resp, err := h.SuggestRoutesForUser(r.Context(), userID, req)
	if err != nil {
		if suggestErr, ok := errors.AsType[routeSuggestionError](err); ok {
			httputil.WriteProblem(w, suggestErr.Status, suggestErr.Title, suggestErr.Detail, suggestErr.Code, r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Routing Error", publicerr.Text(err), r.URL.Path)
		return
	}
	if resp.NoCandidates {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no candidate pool built", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// SuggestRoutesForUser runs the route suggestion engine without an HTTP request.
// It is used by the HTTP handler and by internal callers such as agent tools.
func (h *Handler) SuggestRoutesForUser(ctx context.Context, userID string, req RouteSuggestionRequest) (RouteSuggestionResponse, error) {
	if reason := h.featureUnavailableReasonWithContext(ctx, capabilities.KeyRouteSuggestion); reason != "" {
		return RouteSuggestionResponse{}, routeSuggestionUnavailable(reason)
	}
	if err := normalizeSuggestionRequest(&req); err != nil {
		return RouteSuggestionResponse{}, err
	}
	if h.GraphManager == nil {
		return RouteSuggestionResponse{}, routeSuggestionUnavailable(capabilities.ReasonMissingArtifacts)
	}
	router := h.GraphManager.UnifiedRouter()
	if router == nil {
		return RouteSuggestionResponse{}, routeSuggestionUnavailable(capabilities.ReasonMissingArtifacts)
	}
	cfg, settings, err := h.suggestionCostConfig(ctx, userID, req)
	if err != nil {
		return RouteSuggestionResponse{}, err
	}

	profile := settings.Profile
	start := routing.LatLon{Lat: req.Start[1], Lon: req.Start[0]}

	// Step 1: reach the turnaround distance before fixing the cost limit.
	reachable, rs, truncated, err := router.FindRoundTripNodes(
		ctx, start.Lat, start.Lon, cfg, req.TargetDistanceM)
	if err != nil {
		slog.Error("suggest routes: FindRoundTripNodes failed", "error", err, "user_id", userID)
		return RouteSuggestionResponse{}, routeSuggestionFailed("reachability query failed")
	}

	resp := RouteSuggestionResponse{
		Suggestions: []RouteSuggestion{}, CoverageAvailable: h.coverageLoaded(), PartialSearch: truncated,
	}
	if len(reachable) == 0 {
		return resp, nil
	}

	// Step 2: Build candidate pool (filter + sort + truncate + diversify)
	maxVariants := *req.MaxVariants
	filtered, pool := buildCandidatePool(reachable, start.Lat, start.Lon, req.TargetDistanceM, maxVariants)
	routingMetricDiversityPoolSize.Observe(float64(len(pool)))
	if len(pool) == 0 {
		resp.NoCandidates = true
		return resp, nil
	}

	// Step 3: Build all candidates in parallel.
	ctx60, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	built := h.buildRouteCandidates(ctx60, router, rs, filtered, pool, start, cfg, routing.ProfileBaselineAvgFlat(profile))
	if len(built) == 0 {
		return RouteSuggestionResponse{}, routeSuggestionFailed("no routes built")
	}

	// Step 4: Derive candidate metrics (nullable GreenScore / CalmScore) and
	// pick diverse indices.
	selectedIdx := routing.PickDiverseIndices(deriveCandidateMetrics(built), req.TargetDistanceM, req.TargetAscentM, maxVariants)

	// Lead the selected loops from the chosen start. What follows describes them
	// as the user sees them.
	beginAtStart(ctx60, router, rs, built, selectedIdx, start, cfg)

	// Step 5: Assign labels and descriptors. The result is sorted by DistanceM.
	labeled := assignLabels(built, selectedIdx, req.TargetDistanceM, resp.CoverageAvailable, profile)
	countLabeledRoutes(labeled, resp.CoverageAvailable)

	// Step 6: Build the response.
	summits := h.summitsPerVariant(ctx, userID, labeled)
	for i, lr := range labeled {
		resp.Suggestions = append(resp.Suggestions, newRouteSuggestion(i+1, settings, req, lr, summits[i], cfg))
	}
	return resp, nil
}

func routeSuggestionUnavailable(reason string) routeSuggestionError {
	return routeSuggestionError{Status: http.StatusServiceUnavailable, Title: "Feature Unavailable", Detail: "feature route_suggestion is unavailable: " + reason, Code: "feature_unavailable"}
}

func badRouteSuggestionRequest(detail string) routeSuggestionError {
	return routeSuggestionError{Status: http.StatusBadRequest, Title: "Bad Request", Detail: detail}
}

func routeSuggestionFailed(detail string) routeSuggestionError {
	return routeSuggestionError{Status: http.StatusInternalServerError, Title: "Routing Error", Detail: detail}
}

// normalizeSuggestionRequest checks the request and replaces missing and
// exaggerated values.
func normalizeSuggestionRequest(req *RouteSuggestionRequest) error {
	if !validLatLng(req.Start[1], req.Start[0]) {
		return badRouteSuggestionRequest("start coordinates out of range")
	}
	if req.End != nil && !validLatLng(req.End[1], req.End[0]) {
		return badRouteSuggestionRequest("end coordinates out of range")
	}
	if req.TargetDistanceM <= 0 {
		req.TargetDistanceM = 10000 // default 10 km
	}
	if !routing.ValidSurfaceTendency(req.SurfaceTendency) {
		return badRouteSuggestionRequest("surface_tendency must be one of: trails, forest_roads, mixed, paved")
	}

	if lp := req.LandscapePrefs; lp != nil {
		for _, weight := range []*int{&lp.Forest, &lp.Water, &lp.Protected} {
			*weight = max(0, min(*weight, 10))
		}
		for _, weight := range []*float32{lp.LowNoise, lp.LowTraffic} {
			if weight == nil {
				continue
			}
			*weight = max(0, min(*weight, 10))
		}
	}
	if req.MaxVariants == nil {
		req.MaxVariants = new(3)
	}
	*req.MaxVariants = max(1, min(*req.MaxVariants, 5))
	return nil
}

// suggestionCostConfig returns the costs of the requested profile with the
// limits and the surfaces of the request, and the settings to use for further legs.
func (h *Handler) suggestionCostConfig(ctx context.Context, userID string, req RouteSuggestionRequest) (*routing.CostConfig, routing.ProfileConfig, error) {
	profileCfg, err := h.suggestionProfile(ctx, userID, req)
	if err != nil {
		return nil, routing.ProfileConfig{}, err
	}
	if req.MaxSacScale != nil {
		profileCfg.MaxSacScale = new(max(-1, min(*req.MaxSacScale, 6)))
	}
	if req.MaxMtbScale != nil {
		profileCfg.MaxMtbScale = new(max(-1, min(*req.MaxMtbScale, 5)))
	}
	routing.ApplySurfaceTendency(&profileCfg, req.SurfaceTendency)
	if prefs := req.LandscapePrefs; prefs != nil {
		apply := func(target **float32, value *float32) {
			if value != nil {
				*target = new(*value / 10)
			}
		}
		apply(&profileCfg.NoisePenalty, prefs.LowNoise)
		apply(&profileCfg.TrafficPenalty, prefs.LowTraffic)
	}

	// A suggested loop stays on land: nobody asked for a crossing, and the last ship
	// back may be gone. The settings for further legs keep the choice of the user, who
	// gets a ferry by placing points on both sides.
	onLand := profileCfg
	onLand.AllowFerries = new(false)
	cfg, err := routing.RouteCosts(onLand, req.IgnorePathBans)
	if err != nil {
		slog.Error("suggest routes: BuildCostConfig failed", "error", err, "profile", profileCfg.Profile)
		return nil, routing.ProfileConfig{}, routeSuggestionFailed("failed to build cost config")
	}
	profileCfg.Name = ""
	return cfg, profileCfg, nil
}

// A catalogue ID, an inline configuration and an internal selection are
// mutually exclusive. Only older clients select custom profiles by name.
func (h *Handler) suggestionProfile(ctx context.Context, userID string, req RouteSuggestionRequest) (routing.ProfileConfig, error) {
	if req.StoredProfile != nil {
		if req.Profile != "" || req.ProfileID != "" || req.ProfileConfig != nil {
			return routing.ProfileConfig{}, badRouteSuggestionRequest("two routing profiles given")
		}
		req.ProfileSportOverride = false
		return storedSuggestionProfile(req.StoredProfile, req)
	}
	if req.ProfileID != "" && (req.Profile != "" || req.ProfileConfig != nil) {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("two routing profiles given")
	}
	if req.ProfileConfig != nil {
		return plannerSuggestionProfile(*req.ProfileConfig, req)
	}
	if name := profileMap[req.Profile]; name != "" {
		if !req.ProfileSportOverride && !builtinProfileMatchesSuggestionRequest(name, req) {
			return routing.ProfileConfig{}, badRouteSuggestionRequest("profile does not match requested sport tuple")
		}
		return routing.ProfileConfig{Profile: name}, nil
	}
	return h.catalogSuggestionProfile(ctx, userID, req)
}

func (h *Handler) catalogSuggestionProfile(ctx context.Context, userID string, req RouteSuggestionRequest) (routing.ProfileConfig, error) {
	if h.DB == nil {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("unknown routing profile")
	}
	var chosen *database.RoutingProfile
	var err error
	if req.ProfileID != "" {
		chosen, err = database.VisibleRoutingProfile(ctx, h.DB.Pool, userID, req.ProfileID)
	} else {
		chosen, err = h.DB.GetRoutingProfileByNameOrGlobal(ctx, userID, req.Profile)
	}
	if err != nil || chosen == nil {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("unknown routing profile")
	}
	return storedSuggestionProfile(chosen, req)
}

func plannerSuggestionProfile(cfg routing.ProfileConfig, req RouteSuggestionRequest) (routing.ProfileConfig, error) {
	if cfg.Profile == "" || cfg.Profile != req.Profile {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("invalid routing profile settings")
	}
	if err := routing.ValidateProfileConfig(cfg); err != nil {
		return routing.ProfileConfig{}, badRouteSuggestionRequest(err.Error())
	}
	preds := cfg.Predicates
	if len(preds) == 0 && len(cfg.SportTypes) == 0 {
		preds = routing.DefaultPredicates(cfg.Profile)
	}
	mapping := database.RoutingProfile{Predicates: preds, SportTypes: cfg.SportTypes, ModifierFilters: cfg.ModifierFilters}
	if !req.ProfileSportOverride && !routingProfileMatchesSuggestionRequest(mapping, req) {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("profile does not match requested sport tuple")
	}
	return cfg, nil
}

func storedSuggestionProfile(chosen *database.RoutingProfile, req RouteSuggestionRequest) (routing.ProfileConfig, error) {
	if !req.ProfileSportOverride && !routingProfileMatchesSuggestionRequest(*chosen, req) {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("profile does not match requested sport tuple")
	}
	cfg, err := routing.StoredProfile(chosen.BaseProfile, chosen.Config)
	if err != nil {
		return routing.ProfileConfig{}, badRouteSuggestionRequest("routing profile cannot be read")
	}
	cfg.Predicates, cfg.SportTypes, cfg.ModifierFilters = chosen.Predicates, chosen.SportTypes, chosen.ModifierFilters
	return cfg, nil
}

// buildRouteCandidates builds the loops of the pool in parallel and returns
// those that succeeded, in the order of the pool.
func (h *Handler) buildRouteCandidates(
	ctx context.Context,
	router *routing.UnifiedRouter,
	rs *routing.ReachableState,
	reachable []routing.ReachableNode,
	pool []routing.CandidateSelection,
	start routing.LatLon,
	cfg *routing.CostConfig,
	baselineAvgFlat float32,
) []RouteCandidate {
	opts := DefaultRoundTripOptions()
	candidates := make([]*RouteCandidate, len(pool))
	var eg errgroup.Group
	eg.SetLimit(h.GraphManager.MaxConcurrentRoutes())
	for i, sel := range pool {
		eg.Go(func() error {
			c, err := h.buildRouteCandidate(ctx, router, rs, reachable, sel,
				start.Lat, start.Lon, cfg, opts, baselineAvgFlat)
			if err != nil {
				slog.Warn("route candidate failed", "nodeIdx", sel.NodeIdx, "err", err)
				routingMetricCandidatesBuiltTotal.WithLabelValues("error").Inc()
				return nil // soft failure — skip this candidate
			}
			candidates[i] = c
			routingMetricCandidatesBuiltTotal.WithLabelValues("ok").Inc()
			return nil
		})
	}
	_ = eg.Wait()

	built := make([]RouteCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c != nil {
			built = append(built, *c)
		}
	}
	return built
}

// countLabeledRoutes updates the metrics of a response: the coverage, every
// descriptor and whether any route has enough outdoor tags.
func countLabeledRoutes(labeled []LabeledRoute, coverageAvailable bool) {
	routingMetricCoverageAvailable.WithLabelValues(strconv.FormatBool(coverageAvailable)).Inc()
	for _, lr := range labeled {
		for _, d := range lr.Descriptors {
			routingMetricDescriptorAssigned.WithLabelValues(d.Key).Inc()
		}
	}

	// Thresholds are centralised in route_labels.go — do not hardcode here.
	outdoorGate := defaultOutdoorThresholds.CoverageGatePct
	anyOutdoor := slices.ContainsFunc(labeled, func(lr LabeledRoute) bool {
		c := lr.Candidate
		return c.TaggedPctMtb >= outdoorGate ||
			c.TaggedPctSac >= outdoorGate ||
			c.TaggedPctTv >= outdoorGate ||
			c.TaggedPctVia >= exposedCoverageFloor
	})
	routingMetricOutdoorCoverageAvailable.WithLabelValues(strconv.FormatBool(anyOutdoor)).Inc()
}

// summitsPerVariant finds the summits along every route within the radius of the
// user. The queries run in parallel so that their round trips overlap. A route
// whose query fails has no summits.
//
// h.DB is nil when the handler is constructed without a database (e.g. offline
// routing-only deployments or unit-test harnesses that do not provision DB).
// In that case summit detection is skipped.
func (h *Handler) summitsPerVariant(ctx context.Context, userID string, labeled []LabeledRoute) [][]database.PassedSummit {
	radiusM := h.summitDetectionRadiusM(ctx, userID, "get enrichment settings failed; falling back to default radius")
	perVariant := make([][]database.PassedSummit, len(labeled))
	if h.DB == nil || h.DB.Pool == nil || radiusM <= 0 {
		return perVariant
	}
	var eg errgroup.Group
	eg.SetLimit(4) // cap at 4 concurrent PostGIS queries
	for i, lr := range labeled {
		if len(lr.Candidate.Merged.Coordinates) < 2 {
			continue // approach-only or empty: skip, leave slot nil
		}
		eg.Go(func() error {
			perVariant[i] = h.summitsAlongVariant(ctx, lr, radiusM)
			return nil
		})
	}
	_ = eg.Wait() // errors impossible — all goroutines return nil
	return perVariant
}

// summitsAlongVariant finds the summits along one route. An error is logged and
// leaves the route without summits.
func (h *Handler) summitsAlongVariant(ctx context.Context, lr LabeledRoute, radiusM float64) []database.PassedSummit {
	wkbBytes, err := coordsToLineStringWKB(lr.Candidate.Merged.Coordinates)
	if err != nil {
		if !errors.Is(err, errTooFewCoords) {
			slog.Warn("summit-along-geom: WKB failed", "err", err, "variant", lr.VariantID)
		}
		return nil
	}
	summits, err := database.FindSummitsAlongGeom(ctx, h.DB.Pool, wkbBytes, radiusM)
	if err != nil {
		slog.Warn("summits along route failed", "variant", lr.VariantID, "error", err)
		return nil
	}
	return summits
}

// ascentTargetAchieved reports whether a climb is close enough to the requested
// one. Without a request, every climb is.
func ascentTargetAchieved(req RouteSuggestionRequest, ascentM float64) bool {
	if req.TargetAscentM == nil {
		return true
	}
	tolerance := 0.2
	if req.AscentTolerancePct != nil {
		tolerance = *req.AscentTolerancePct / 100.0
	}
	return math.Abs(ascentM-*req.TargetAscentM) <= tolerance**req.TargetAscentM
}

// newRouteSuggestion describes a selected route in the response.
func newRouteSuggestion(variant int, settings routing.ProfileConfig, req RouteSuggestionRequest, lr LabeledRoute, summits []database.PassedSummit, cfg *routing.CostConfig) RouteSuggestion {
	c := lr.Candidate
	merged := c.Merged

	descriptors := lr.Descriptors
	if descriptors == nil {
		descriptors = []VariantDescriptor{}
	}
	// Single fused pass over edge tags.
	ranges := computeAllRanges(merged.EdgeCoordStart, merged.EdgeTags1, merged.EdgeTags2, len(merged.Coordinates)-1)

	return RouteSuggestion{
		Variant:                variant,
		Profile:                settings.Profile,
		ProfileID:              req.ProfileID,
		ProfileConfig:          settings,
		IgnoredPathBansM:       merged.IgnoredPathBansM(cfg),
		ViaPoint:               [2]float64{c.ViaLon, c.ViaLat},
		VariantID:              lr.VariantID,
		VariantLabelKey:        lr.VariantLabelKey,
		DistanceM:              c.WaysDistanceM,
		TotalDistanceM:         c.DistanceM,
		AscentM:                c.AscentM,
		DescentM:               c.DescentM,
		AvgFlat:                float64(c.AvgFlat),
		LoopQuality:            string(c.LoopQuality),
		OverlapPct:             c.OverlapPct,
		DistanceTargetAchieved: math.Abs(c.DistanceM-req.TargetDistanceM) <= 0.15*req.TargetDistanceM,
		AscentTargetAchieved:   ascentTargetAchieved(req, c.AscentM),
		GeoJSON:                json.RawMessage(merged.ToGeoJSON()),
		IsFallback:             c.LoopQuality == LoopQualityOutAndBack,
		SameWayBack:            merged.ReturnsOnWayOut(c.Leg2),
		Descriptors:            descriptors,
		ForestPct:              c.MergedForestPct,
		ProtectedPct:           c.MergedProtectedArea,
		ForestRanges:           ranges.Forest,
		ProtectedRanges:        ranges.Protected,
		SacRanges:              ranges.Sac,
		MtbRanges:              ranges.Mtb,
		VfRanges:               ranges.Vf,
		VfUnknownRanges:        ranges.VfUnknown,
		SummitsPassed:          toResponseSummits(summits),
		ElevationProfile:       merged.ElevationProfile,
	}
}

// beginAtStart leads the selected loops from the chosen start. The search and
// the selection use lines from the nearest node instead. A loop that cannot
// begin at the start keeps that line.
func beginAtStart(
	ctx context.Context,
	router *routing.UnifiedRouter,
	rs *routing.ReachableState,
	pool []RouteCandidate,
	selectedIdx []int,
	start routing.LatLon,
	cfg *routing.CostConfig,
) {
	var eg errgroup.Group
	for _, idx := range selectedIdx {
		eg.Go(func() error {
			c := &pool[idx]
			leg1, err := router.ReconstructFromPlace(ctx, rs, c.StateID, start, cfg)
			if err != nil {
				slog.Warn("suggested loop does not begin at its start", "node", c.NodeID, "err", err)
			}
			if err != nil || leg1 == nil {
				return nil
			}
			c.setLine(routing.MergeLegs([]*routing.RouteResult{leg1, c.Leg2}))
			return nil
		})
	}
	_ = eg.Wait() // no goroutine returns an error
}

// buildRouteCandidate constructs a RouteCandidate from a CandidateSelection by
// calling suggestRoundTripVariant and merging coverage from Leg-1 (Pareto state)
// and Leg-2 (edge-level aggregation).
func (h *Handler) buildRouteCandidate(
	ctx context.Context,
	router *routing.UnifiedRouter,
	rs *routing.ReachableState,
	reachable []routing.ReachableNode,
	sel routing.CandidateSelection,
	startLat, startLon float64,
	cfg *routing.CostConfig,
	opts RoundTripOptions,
	baselineAvgFlat float32,
) (*RouteCandidate, error) {
	if sel.NodeIdx < 0 || sel.NodeIdx >= len(reachable) {
		return nil, fmt.Errorf("buildRouteCandidate: NodeIdx %d out of range (len=%d)",
			sel.NodeIdx, len(reachable))
	}
	if sel.StateIdx < 0 || sel.StateIdx >= len(reachable[sel.NodeIdx].States) {
		return nil, fmt.Errorf("buildRouteCandidate: StateIdx %d out of range for node %d (len=%d)",
			sel.StateIdx, sel.NodeIdx, len(reachable[sel.NodeIdx].States))
	}

	res, err := suggestRoundTripVariant(ctx, router, rs, startLat, startLon, &reachable[sel.NodeIdx], sel.StateIdx, cfg, opts, baselineAvgFlat)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}

	merged := routing.MergeLegs([]*routing.RouteResult{res.Leg1, res.Leg2})

	// Leg-1 coverage from Pareto state (distance-weighted averages already computed).
	state := &reachable[sel.NodeIdx].States[sel.StateIdx]
	leg1Dist := state.DistanceM

	// Leg-2 coverage via edge-level aggregation.
	leg2Cov := aggregateLeg2Coverage(res.Leg2.EdgeHandles, router.Reader())

	mergedForest := mergeCoverage(state.ForestPct, leg1Dist, leg2Cov.Forest, leg2Cov.DistM)
	mergedNoise := mergeCoverage(state.NoiseScore, leg1Dist, leg2Cov.Noise, leg2Cov.DistM)
	mergedTraffic := mergeCoverage(state.TrafficClass, leg1Dist, leg2Cov.Traffic, leg2Cov.DistM)
	mergedProtected := mergeCoverage(state.ProtectedArea, leg1Dist, leg2Cov.Protected, leg2Cov.DistM)
	mergedRiver := mergeCoverage(state.RiverProximity, leg1Dist, leg2Cov.River, leg2Cov.DistM)

	hasCov := leg2Cov.HasAnyCov ||
		state.ForestPct > 0 ||
		state.NoiseScore > 0 ||
		state.TrafficClass > 0 ||
		state.ProtectedArea > 0 ||
		state.RiverProximity > 0

	// F26: outdoor-tag aggregation.
	outdoor := aggregateLegOutdoor(merged.EdgeHandles, router.Reader())
	var taggedPctMtb, taggedPctSac, taggedPctVia, taggedPctTv, intermediatePctTv float32
	if outdoor.DistM > 0 {
		taggedPctMtb = outdoor.TaggedDistMtb / outdoor.DistM
		taggedPctSac = outdoor.TaggedDistSac / outdoor.DistM
		taggedPctVia = outdoor.TaggedDistVia / outdoor.DistM
		taggedPctTv = outdoor.TaggedDistTv / outdoor.DistM
		intermediatePctTv = outdoor.IntermediateDistTv / outdoor.DistM
	}

	c := &RouteCandidate{
		StateID:              reachable[sel.NodeIdx].StateSlabIDs[sel.StateIdx],
		NodeID:               reachable[sel.NodeIdx].NodeID,
		ViaLat:               reachable[sel.NodeIdx].Lat,
		ViaLon:               reachable[sel.NodeIdx].Lon,
		Leg1:                 res.Leg1,
		Leg2:                 res.Leg2,
		AvgFlat:              merged.AvgFlat(),
		MergedForestPct:      mergedForest,
		MergedRiverProximity: mergedRiver,
		MergedProtectedArea:  mergedProtected,
		MergedNoiseScore:     mergedNoise,
		MergedTrafficClass:   mergedTraffic,
		HasCoverage:          hasCov,
		LoopQuality:          res.LoopQuality,
		OverlapPct:           res.OverlapPct,

		// F26 outdoor
		MaxMtbScale:          outdoor.MaxMtbScale,
		MaxSacScale:          outdoor.MaxSacScale,
		MaxViaFerrataScale:   outdoor.MaxViaFerrataScale,
		HasViaFerrataHighway: outdoor.HasViaFerrataHighway,
		MaxTrailVisibility:   outdoor.MaxTrailVisibility,
		IntermediatePctTv:    intermediatePctTv,
		TaggedPctMtb:         taggedPctMtb,
		TaggedPctSac:         taggedPctSac,
		TaggedPctVia:         taggedPctVia,
		TaggedPctTv:          taggedPctTv,
	}
	c.setLine(merged)
	return c, nil
}

// filterByDistanceBand selects reachable nodes where at least one Pareto state
// distance falls within [target*lowPct, target*highPct].
func filterByDistanceBand(reachable []routing.ReachableNode, target, lowPct, highPct float32) []routing.ReachableNode {
	var out []routing.ReachableNode
	lowM := target * lowPct
	highM := target * highPct
	for _, rn := range reachable {
		for _, s := range rn.States {
			if s.DistanceM >= lowM && s.DistanceM <= highM {
				out = append(out, rn)
				break // node has at least one matching state
			}
		}
	}
	return out
}

// buildCandidatePool applies distance-band filtering, deterministic sorting,
// hard-size truncation (O(n²) guard in BuildCandidatePool), and delegates to
// routing.BuildCandidatePool. Returns the filtered reachable-set and the
// selected candidate pool.
//
// Pure computation — emits only prometheus metrics (truncation counter) and
// slog warnings on truncation. No HTTP writes.
func buildCandidatePool(
	reachable []routing.ReachableNode,
	startLat, startLon float64,
	targetDistanceM float64,
	maxVariants int,
) (filtered []routing.ReachableNode, pool []routing.CandidateSelection) {
	targetHalfDistM := float32(targetDistanceM / 2)
	filtered = filterByDistanceBand(reachable, targetHalfDistM, 0.5, routing.MaxTurnaroundFactor)
	if len(filtered) == 0 {
		// The start itself is no turning point: the loop would have no length.
		filtered = slices.DeleteFunc(slices.Clone(reachable), func(n routing.ReachableNode) bool {
			return !slices.ContainsFunc(n.States, func(s routing.NodePareto) bool { return s.DistanceM > 0 })
		})
	}

	// Sort filtered nodes by NodeID for deterministic variant selection across calls.
	slices.SortFunc(filtered, func(a, b routing.ReachableNode) int {
		if a.NodeID < b.NodeID {
			return -1
		}
		if a.NodeID > b.NodeID {
			return 1
		}
		return 0
	})

	// Hard limit to prevent O(n²) in BuildCandidatePool with huge pools.
	const maxVariantPool = 10000
	if len(filtered) > maxVariantPool {
		originalSize := len(filtered)
		filtered = filtered[:maxVariantPool]
		routingMetricCandidatePoolTruncated.Inc()
		slog.Warn("candidate pool truncated", "limit", maxVariantPool, "original_size", originalSize)
	}

	poolSize := min(maxVariants+2, 7)

	minDist := routing.MinVariantDistanceM(targetDistanceM)
	pool = routing.BuildCandidatePool(filtered, startLat, startLon, targetDistanceM, poolSize, minDist)
	if len(pool) < poolSize && minDist > 0 {
		relaxed := routing.BuildCandidatePool(filtered, startLat, startLon, targetDistanceM, poolSize, 0)
		for _, sel := range relaxed {
			if candidateSelectionInPool(pool, sel) {
				continue
			}
			pool = append(pool, sel)
			if len(pool) >= poolSize {
				break
			}
		}
	}
	return filtered, pool
}

func candidateSelectionInPool(pool []routing.CandidateSelection, want routing.CandidateSelection) bool {
	for _, sel := range pool {
		if sel.NodeIdx == want.NodeIdx && sel.StateIdx == want.StateIdx {
			return true
		}
	}
	return false
}

// deriveCandidateMetrics converts built RouteCandidates into CandidateMetrics,
// deriving nullable GreenScore (avg of forest/river/protected-area fractions)
// and CalmScore (1 - avg of clamped traffic + noise). Coverage-less candidates
// produce nil scores.
//
// Pure computation. No external effects.
func deriveCandidateMetrics(built []RouteCandidate) []routing.CandidateMetrics {
	metrics := make([]routing.CandidateMetrics, len(built))
	for i, c := range built {
		m := routing.CandidateMetrics{
			DistanceM: c.WaysDistanceM,
			AscentM:   c.WholeWaysAscentM,
			AvgFlat:   c.AvgFlat,
			NodeID:    c.NodeID,
		}
		if c.HasCoverage && (c.MergedForestPct > 0 || c.MergedRiverProximity > 0 || c.MergedProtectedArea > 0) {
			green := (c.MergedForestPct + c.MergedRiverProximity + c.MergedProtectedArea) / 3.0
			m.GreenScore = &green
		}
		if c.HasCoverage && (c.MergedTrafficClass > 0 || c.MergedNoiseScore > 0) {
			trafficClamped := c.MergedTrafficClass
			if trafficClamped > 1.0 {
				trafficClamped = 1.0
			}
			calm := 1.0 - (trafficClamped+c.MergedNoiseScore)/2.0
			if calm < 0 {
				calm = 0
			}
			if calm > 1 {
				calm = 1
			}
			m.CalmScore = &calm
		}
		metrics[i] = m
	}
	return metrics
}
