package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/routing"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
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

	if len(req.Via) > 0 {
		wp := make([]routing.LatLon, 0, len(req.Via)+2)
		wp = append(wp, routing.LatLon{Lat: req.From[0], Lon: req.From[1]})
		for _, v := range req.Via {
			wp = append(wp, routing.LatLon{Lat: v[0], Lon: v[1]})
		}
		wp = append(wp, routing.LatLon{Lat: req.To[0], Lon: req.To[1]})
		result, err = unifiedRouter.RouteVia(ctx, wp, cfg)
	} else {
		result, err = unifiedRouter.Route(ctx, routing.RouteRequest{
			FromLat: req.From[0], FromLon: req.From[1],
			ToLat: req.To[0], ToLon: req.To[1],
		}, cfg)
	}

	duration := time.Since(start)

	if err != nil {
		status := "error"
		if errors.Is(err, routing.ErrNoRoute) {
			status = "no_route"
		} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			status = "timeout"
		}
		slog.Warn("route failed",
			"from", req.From, "to", req.To,
			"via_count", len(req.Via),
			"duration_ms", duration.Milliseconds(),
			"status", status,
			"error", err)
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status": status,
			"error":  err.Error(),
		})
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

// RebuildLandmarks runs ONLY the landmark preprocessing on existing tiles.
// Does NOT rebuild tiles. Use when tiles exist but landmarks need recomputing.
// POST /admin/routing/rebuild-landmarks
func (h *Handler) RebuildLandmarks(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeature(w, r, capabilities.KeyRoutingTiles) {
		return
	}
	if h.GraphManager == nil {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "routing not configured"})
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	graphPath := h.Config.RoutingGraphPath
	tileDir := filepath.Join(filepath.Dir(graphPath), "tiles")

	entityName := "Landmarks"
	jobID, busy, err := h.insertGeodataJob(r.Context(), userID, "tile_build", nil, &entityName, 0)
	if err != nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to create job"})
		return
	}
	if busy {
		writeGeodataBusy(w, "tile_build")
		return
	}
	jobMeta := adminJobI18n{
		MessageCode: "admin.routing.landmarks.started",
		StatusCode:  "started",
		EntityKey:   "routing.landmarks",
	}
	h.setBackgroundJobI18nMetadata(r.Context(), jobID, jobMeta)

	tasks.GoJob(jobID, func(ctx context.Context) {
		meta, landmarkErr := routing.RunUnifiedLandmarkPreprocessing(ctx, tileDir,
			h.DB.Pool, // pass DB pool for crossing queries
			func(step string, current, total int) {
				_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, step)
			})
		h.recordGeodataChange(h.DB.Pool, geodataChange{kinds: []geodata.ReloadKind{geodata.ReloadRouting}})
		if landmarkErr != nil {
			slog.Error("landmark rebuild failed", "error", landmarkErr, "job_id", jobID)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, true, legacyJobErrorText(ctx, landmarkErr))
		} else {
			slog.Info("landmark rebuild completed", "job_id", jobID, "landmarks", meta.LandmarkCount)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, false, "")
		}
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, map[string]any{"status": "started"}, jobMeta))
}

// BuildBRouterSegments builds BRouter rd5 segment files from the local source
// files of the requested areas (all areas when none are named).
// This is a standalone endpoint — does NOT trigger OSM reimport or enrichment.
// POST /admin/routing/build-brouter-segments
func (h *Handler) BuildBRouterSegments(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyBRouterSegmentBuild) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		// Regions names areas by id; empty = every area whose source files
		// are on disk.
		Regions []string `json:"regions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		// No body is fine — build from all available source files
		req.Regions = nil
	}

	labels, pbfFiles, err := segmentBuildSources(r.Context(), h.DB.Pool,
		geodata.Dirs{OSM: h.Config.OSMDataDir}, req.Regions)
	var unknown unknownAreaError
	switch {
	case errors.As(err, &unknown):
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "unknown area: " + string(unknown),
		})
		return
	case err != nil:
		slog.Error("brouter segment build: resolve areas", "error", err)
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "could not list areas",
		})
		return
	case len(pbfFiles) == 0:
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"error": "no PBF files found for any area",
		})
		return
	}

	// Concurrent-Guard
	if running, _ := h.DB.HasRunningJobGlobal(r.Context(), "brouter_segment_build"); running {
		httputil.WriteJSON(w, http.StatusOK, adminJobAcceptedResponse("", map[string]any{"status": "already_running"}, adminJobI18n{
			MessageCode: "admin.brouter.segments.build.already_running",
			StatusCode:  "already_running",
			EntityKey:   "brouter.segments.build",
			Params:      map[string]any{"job_type": "brouter_segment_build"},
		}))
		return
	}

	entityName := "BRouter Segments: " + strings.Join(labels, ", ")
	jobID, busy, err := h.insertGeodataJob(r.Context(), userID,
		"brouter_segment_build", nil, &entityName, 100)
	if err != nil {
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "failed to create job",
		})
		return
	}
	if busy {
		writeGeodataBusy(w, "brouter_segment_build")
		return
	}
	jobMeta := adminJobI18n{
		MessageCode: "admin.brouter.segments.build.started",
		StatusCode:  "started",
		EntityKey:   "brouter.segments.build",
		Params:      map[string]any{"region_count": len(labels)},
	}
	h.setBackgroundJobI18nMetadata(r.Context(), jobID, jobMeta)

	tasks.GoJob(jobID, func(ctx context.Context) {
		osmDataDir := h.Config.OSMDataDir
		segmentsDir := h.Config.BRouterSegmentsDir

		pipeline := &osmregions.Pipeline{
			Pool:    h.DB.Pool,
			DataDir: osmDataDir,
			DBURL:   os.Getenv("DATABASE_URL"),
		}
		reporter := &jobReporter{db: h.DB, jobID: jobID, stop: ctx}

		// Segments are read by the routing service from disk: no reader of
		// this process to reload.
		err := pipeline.BuildBRouterSegments(ctx, osmregions.BRouterPaths{
			ProfilesDir: h.Config.BRouterProfilesDir,
			DEMDir:      h.Config.DEMDataDir,
		}, pbfFiles, osmDataDir, segmentsDir, reporter)
		h.recordGeodataChange(h.DB.Pool, geodataChange{segments: true})
		if err != nil {
			slog.Error("BRouter segment build failed", "error", err, "job_id", jobID)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, true, legacyJobErrorText(ctx, err))
		} else {
			slog.Info("BRouter segment build completed", "job_id", jobID)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, false, "")
		}
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, map[string]any{
		"status":  "started",
		"regions": labels,
	}, jobMeta))
}

// unknownAreaError names an area id that is not in the area list.
type unknownAreaError string

func (e unknownAreaError) Error() string { return "unknown area: " + string(e) }

// segmentBuildSources resolves the areas of a segment build to their labels
// and the source files on disk. ids names areas (unknownAreaError for an id
// not in the list); empty ids takes every area. Areas being deleted are left
// out, and so are source files missing or empty on disk. A source shared by
// several areas is listed once.
func segmentBuildSources(ctx context.Context, q geodata.Querier, dirs geodata.Dirs, ids []string) (labels, pbfFiles []string, err error) {
	var areas []geodata.Area
	if len(ids) == 0 {
		if areas, err = geodata.ListAreas(ctx, q); err != nil {
			return nil, nil, err
		}
	} else {
		for _, id := range ids {
			a, getErr := geodata.GetArea(ctx, q, id)
			if errors.Is(getErr, geodata.ErrNotFound) {
				return nil, nil, unknownAreaError(id)
			}
			if getErr != nil {
				return nil, nil, getErr
			}
			areas = append(areas, a)
		}
	}
	seen := map[string]bool{}
	for _, a := range areas {
		if a.HasOp(geodata.OpDelete) {
			continue
		}
		found := false
		for _, src := range a.SourceIDs {
			path, pathErr := dirs.SourcePath(src)
			if pathErr != nil {
				continue
			}
			if info, statErr := os.Stat(path); statErr != nil || info.Size() == 0 {
				continue
			}
			found = true
			if !seen[path] {
				seen[path] = true
				pbfFiles = append(pbfFiles, path)
			}
		}
		if found {
			labels = append(labels, a.Label)
		}
	}
	return labels, pbfFiles, nil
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
