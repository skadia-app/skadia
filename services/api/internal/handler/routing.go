package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/routing"

	"github.com/go-chi/chi/v5"
)

// RoutingGraphStatus returns the current routing status based on tile availability.
func (h *Handler) RoutingGraphStatus(w http.ResponseWriter, r *http.Request) {
	if reason := h.featureUnavailableReason(capabilities.KeyBadRouter); reason != "" {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"routing_available": false,
			"configured":        false,
			"available":         false,
			"reason":            reason,
		})
		return
	}
	if h.GraphManager == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"routing_available": false,
		})
		return
	}

	resp := map[string]any{
		"routing_available": h.GraphManager.UnifiedRouter() != nil,
	}

	if tm := h.GraphManager.TileManager(); tm != nil {
		resp["tile_count"] = tm.TileCount()
		resp["tile_cached"] = tm.CachedCount()
	}

	if reader := h.GraphManager.Reader(); reader != nil {
		if tr, ok := reader.(*routing.TiledGraphReader); ok {
			hits, misses, evictions, usedBytes, budgetBytes := tr.CacheStats()
			resp["tile_cache_hits"] = hits
			resp["tile_cache_misses"] = misses
			resp["tile_cache_evictions"] = evictions
			resp["tile_cache_used_bytes"] = usedBytes
			resp["tile_cache_budget_bytes"] = budgetBytes
		}
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// RouteCalculate computes a route using the UnifiedRouter (TiledGraphReader).
// Returns 503 if no routing engine is available.
func (h *Handler) RouteCalculate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}

	if h.GraphManager == nil {
		writeFeatureUnavailable(w, r, capabilities.KeyBadRouter, capabilities.ReasonMissingArtifacts)
		return
	}

	unifiedRouter := h.GraphManager.UnifiedRouter()
	if unifiedRouter == nil {
		writeFeatureUnavailable(w, r, capabilities.KeyBadRouter, capabilities.ReasonMissingArtifacts)
		return
	}

	var req struct {
		From   [2]float64             `json:"from"` // [lat, lon]
		To     [2]float64             `json:"to"`   // [lat, lon]
		Via    [][2]float64           `json:"via"`  // optional [[lat, lon], ...]
		Config *routing.ProfileConfig `json:"config"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid request body",
		})
		return
	}

	// Input validation — system boundary, validate lat/lon ranges
	validCoord := func(lat, lon float64) bool {
		return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180
	}
	if !validCoord(req.From[0], req.From[1]) || !validCoord(req.To[0], req.To[1]) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "lat must be [-90,90], lon must be [-180,180]",
		})
		return
	}
	if len(req.Via) > 25 {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "maximum 25 via points allowed",
		})
		return
	}
	for _, v := range req.Via {
		if !validCoord(v[0], v[1]) {
			httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
				"error": "via point: lat must be [-90,90], lon must be [-180,180]",
			})
			return
		}
	}

	cfg, err := routeCostConfig(req.Config)
	if errors.Is(err, routing.ErrProfilesNotLoaded) {
		writeFeatureUnavailable(w, r, capabilities.KeyBadRouter, capabilities.ReasonMissingProfiles)
		return
	}
	if err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": err.Error(),
		})
		return
	}

	timeout := 30 * time.Second
	if h.Config.RoutingTimeout > 0 {
		timeout = h.Config.RoutingTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	start := time.Now()
	var result *routing.RouteResult

	// Waypoints in request order: from, via…, to.
	points := make([]routePoint, 0, len(req.Via)+2)
	points = append(points, routePoint{Lat: req.From[0], Lon: req.From[1]})
	for _, v := range req.Via {
		points = append(points, routePoint{Lat: v[0], Lon: v[1]})
	}
	points = append(points, routePoint{Lat: req.To[0], Lon: req.To[1]})

	if len(req.Via) > 0 {
		wp := make([]routing.LatLon, 0, len(points))
		for _, p := range points {
			wp = append(wp, routing.LatLon{Lat: p.Lat, Lon: p.Lon})
		}
		result, err = unifiedRouter.RouteVia(ctx, wp, cfg)
	} else {
		result, err = unifiedRouter.Route(ctx, routing.RouteRequest{
			FromLat: req.From[0], FromLon: req.From[1],
			ToLat: req.To[0], ToLon: req.To[1],
		}, cfg)
	}

	duration := time.Since(start)

	if err != nil {
		failure := routeFailure{Status: "error", Error: err.Error()}
		if errors.Is(err, routing.ErrNoRoute) {
			failure.Status = routeStatusNoRoute
		} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			failure.Status = "timeout"
		}
		// A waypoint whose tile is not there cannot snap, which the router
		// reports as no route; only then the tiles are looked up (the
		// request context: the routing deadline may have passed).
		if failure.Status == routeStatusNoRoute {
			failure = h.routeFailureWithData(r.Context(), failure, geodata.KindRoutingTile, points)
		}
		slog.Warn("route failed",
			"from", req.From, "to", req.To,
			"via_count", len(req.Via),
			"duration_ms", duration.Milliseconds(),
			"status", failure.Status,
			"error", err)
		httputil.WriteJSON(w, http.StatusOK, failure)
		return
	}
	slog.Info("route computed",
		"mode", "unified",
		"from", req.From, "to", req.To,
		"via_count", len(req.Via),
		"distance_m", result.DistanceM,
		"ascent_m", result.AscentM,
		"duration_ms", duration.Milliseconds(),
		"pass0_expansions", result.PassStats.Pass0Expansions,
		"pass1_expansions", result.PassStats.Pass1Expansions)

	// V6-Retrofit: Enrichment berechnen, in GeoJSON-Properties mergen.
	// Muster identisch zu route_suggestion.go — nutzt computeAllRanges (ein
	// Pass), aggregateForestProtectedFromResult (distanzgewichtet) und
	// FindSummitsAlongGeom (PostGIS ST_DWithin).
	// NOTE: extras may not contain "elevation_profile" — that key is owned
	// by buildProperties() in result.go (Spec Rev 2.3 §6.1) and a collision
	// here would silently override the canonical value. If a future feature
	// needs to attach profile-related extras, use a different key
	// (e.g., "elevation_profile_meta").
	extras := map[string]any{}

	if len(result.EdgeTags1) > 0 {
		// Use LastEdgeCoordEnd-1 when set to exclude the dst-VE air-line tail from
		// range highlights (F2: dst-VE Range-Bleed fix).
		lastCoord := lastRealCoordIdx(result)
		ranges := computeAllRanges(result.EdgeCoordStart, result.EdgeTags1, result.EdgeTags2, lastCoord)
		// Only set non-nil/non-empty values — mirrors omitempty behaviour of
		// RouteSuggestion JSON fields so that /routing/route-internal and
		// /routes/suggest have symmetric key presence (V6-Retrofit parity).
		if ranges.Sac != nil {
			extras["sac_ranges"] = ranges.Sac
		}
		if ranges.Mtb != nil {
			extras["mtb_ranges"] = ranges.Mtb
		}
		if ranges.Vf != nil {
			extras["vf_ranges"] = ranges.Vf
		}
		if len(ranges.VfUnknown) > 0 {
			extras["vf_unknown_ranges"] = ranges.VfUnknown
		}
		if len(ranges.Forest) > 0 {
			extras["forest_ranges"] = ranges.Forest
		}
		if len(ranges.Protected) > 0 {
			extras["protected_ranges"] = ranges.Protected
		}
	}

	forestPct, protectedPct := aggregateForestProtectedFromResult(result)
	extras["forest_pct"] = forestPct
	extras["protected_pct"] = protectedPct

	// Summit-Gate: nur wenn DB + Coordinates vorhanden.
	// userID ist bereits via httputil.RequireUserID gesetzt (Endpoint ist auth-gated).
	// Analog zum Muster in route_suggestion.go:434-442.
	if h.DB != nil && h.DB.Pool != nil && len(result.Coordinates) >= 2 {
		wkb, wkbErr := coordsToLineStringWKB(result.Coordinates)
		if wkbErr == nil {
			// Radius aus user_enrichment_settings.summit_detection_radius_m
			// (Default 80, Range 10–150) — Muster aus route_suggestion.go:434-442.
			radiusM := 80.0 // Default fallback (matches Migration 000318 DEFAULT)
			if settings, serr := h.DB.GetEnrichmentSettings(ctx, userID); serr == nil && settings != nil {
				radiusM = settings.SummitDetectionRadiusM
			} else if serr != nil {
				slog.Warn("get enrichment settings failed; falling back to default radius",
					"user_id", userID, "error", serr)
			}
			summits, summitErr := database.FindSummitsAlongGeom(ctx, h.DB.Pool, wkb, radiusM)
			if summitErr == nil {
				resp := make([]ResponsePassedSummit, 0, len(summits))
				for _, s := range summits {
					resp = append(resp, toResponseSummit(s))
				}
				// Only emit summits_passed when non-empty — mirrors omitempty on
				// RouteSuggestion.SummitsPassed to prevent shape-divergence between
				// /routing/route-internal and /routes/suggest (V6-Retrofit parity).
				if len(resp) > 0 {
					extras["summits_passed"] = resp
				}
			} else {
				slog.Warn("summits along route failed", "error", summitErr)
			}
		}
	}

	w.Header().Set("Content-Type", "application/geo+json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(result.ToGeoJSONWithExtras(extras)); err != nil {
		slog.Warn("route response write failed", "error", err)
	}
}

// HandleGetProfileDefaults returns the full default ProfileConfig for a profile.
// GET /api/v1/routing/profiles/{name}
func (h *Handler) HandleGetProfileDefaults(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}
	name := chi.URLParam(r, "name")
	p, err := routing.ProfileDefaults(name)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, p)
}

// routeCostConfig returns the cost configuration of a route request: the
// named profile with its overrides, the default profile with the legacy
// overrides of a request without a profile name, or the default profile.
// It returns routing.ErrProfilesNotLoaded while no profiles are loaded.
func routeCostConfig(c *routing.ProfileConfig) (*routing.CostConfig, error) {
	if !routing.ProfilesLoaded() {
		return nil, routing.ErrProfilesNotLoaded
	}
	if c != nil && c.Profile != "" {
		return routing.BuildCostConfig(*c)
	}
	cfg := routing.DefaultCostConfig()
	if cfg == nil {
		return nil, routing.ErrProfilesNotLoaded
	}
	if c == nil {
		return cfg, nil
	}
	// Legacy mode: no profile name, apply individual overrides to default.
	if c.UphillCost != nil {
		cfg.UphillCost = *c.UphillCost
	}
	if c.DownhillCost != nil {
		cfg.DownhillCost = *c.DownhillCost
	}
	if c.Pass0Coefficient != nil {
		cfg.Pass0Coefficient = *c.Pass0Coefficient
	}
	if c.ElevPenaltyBuffer != nil {
		cfg.ElevPenaltyBuffer = *c.ElevPenaltyBuffer
	}
	if c.ElevMaxBuffer != nil {
		cfg.ElevMaxBuffer = *c.ElevMaxBuffer
	}
	cfg.MaxLatentCost = cfg.ElevMaxBuffer * max(cfg.UphillCost, cfg.DownhillCost)
	if c.SnapThresholdM != nil {
		cfg.SnapThresholdM = *c.SnapThresholdM
	}
	return cfg, nil
}
