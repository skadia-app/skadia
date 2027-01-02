package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/mcpserver"
	agenttools "github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func wireAgent(h *handler.Handler, cfg *config.Config) {
	db := h.DB
	confirmMgr := agent.NewConfirmationManagerWithPool(db.Pool, 5*time.Minute)
	shutdown.Service("agent-confirmation-gc", confirmMgr.RunGC)
	llmResolver := agent.NewLLMResolver(db, agent.LLMResolverConfig{
		Pool:           db.Pool,
		Secrets:        cfg.Secrets,
		ContextWindow:  cfg.LLMContextWindow,
		EndpointPolicy: cfg.LLMEndpointPolicy,
	})
	agentSkills, err := agent.LoadSkills("")
	if err != nil {
		slog.Warn("agent skills load failed; continuing without skill context", "error", err)
		agentSkills = map[string]*agent.Skill{}
	}
	toolRegistry := agenttools.NewRegistry()
	agenttools.RegisterAll(toolRegistry)
	toolDeps := &agenttools.Deps{
		DB:                 db,
		Readonly:           db.ReadonlyPool,
		ActivitySync:       h.ActivitySync,
		ML:                 h.ML,
		BRouterURL:         cfg.BRouterURL,
		BRouterSegmentsDir: cfg.BRouterSegmentsDir,
		BRouterProfilesDir: cfg.BRouterProfilesDir,
		DEMDataDir:         cfg.DEMDataDir,
		RoutingGraphPath:   cfg.RoutingGraphPath,
		RoutingTilesDir:    filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "tiles"),
		CoverageBaseDir:    filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage"),
		LLM:                llmResolver,
		SQLAgent:           agent.NewSQLAgent(db),
		Audit:              agent.NewAuditWriter(db),
		Confirm:            confirmMgr,
		Access:             agent.StoredAccess(db),
		PrepareUpload:      h.PrepareUpload(cfg.JWTSecretBytes),
		KeepReceipt:        h.KeepReceipt,
	}
	gateway := agenttools.NewGateway(toolRegistry, toolDeps)
	chatTrustStore := agent.NewPostgresTrustStore(db)
	chatAgent := agent.New(agent.Config{
		DB:             db,
		LLMResolver:    llmResolver,
		ProfileStore:   db,
		Skills:         agentSkills,
		Tools:          agenttools.NewAgentToolRuntime(gateway),
		DefaultProfile: "auto",
		TrustStore:     chatTrustStore,
	})

	h.Confirm = confirmMgr
	h.Agent = chatAgent
	h.WriteTrust = chatTrustStore
	h.LLMResolver = llmResolver
	readerConnections := 0
	if db.ReadonlyPool != nil {
		readerConnections = int(db.ReadonlyPool.Config().MaxConns)
	}
	h.ExternalAgents = mcpserver.New(gateway, readerConnections)

	// Agent tools see the same capabilities as the HTTP gate, including the
	// routing features of the unified router attached to h below. The provider
	// is only called per request, after startup wiring is complete.
	toolDeps.CapabilityProvider = h.RuntimeCapabilities
	h.AgentWriteTools = toolRegistry.WriteTools
	h.AgentExternalWrites = toolRegistry.ExternalWrites
	h.AgentOperations = gateway
	toolDeps.ApprovalPage = approvalPage(h)
	toolDeps.RouteGoalSuggester = routeGoalSuggester(h)
	toolDeps.CoverageAtPoint = h.CoverageAtPoint
	// The graph manager is attached to h later during startup.
	toolDeps.Isochrone = func(ctx context.Context, req routing.IsochroneRequest) (*routing.Isochrone, error) {
		return h.GraphManager.Isochrone(ctx, req)
	}
	toolDeps.StartTagLocationBackfill = h.StartTagLocationBackfill
}

// approvalPage returns the address of the list of waiting changes. Programs pass
// it on to the user, so it has to be complete.
func approvalPage(h *handler.Handler) func() string {
	return func() string {
		if h.Settings == nil {
			return ""
		}
		address, err := h.Settings.AppURL()
		if err != nil {
			return ""
		}
		return strings.TrimRight(address, "/") + "/settings?tab=ai#agent-changes"
	}
}

func routeGoalSuggester(h *handler.Handler) agenttools.RouteGoalSuggester {
	return func(ctx context.Context, userID string, req agenttools.RouteGoalSuggestionRequest) (agenttools.RouteGoalSuggestionResponse, error) {
		resp, err := h.SuggestRoutesForUser(ctx, userID, routeGoalRequest(req))
		if err != nil {
			return agenttools.RouteGoalSuggestionResponse{}, err
		}
		variants := make([]map[string]any, 0, len(resp.Suggestions))
		for _, suggestion := range resp.Suggestions {
			variants = append(variants, routeGoalVariant(suggestion))
		}
		return agenttools.RouteGoalSuggestionResponse{
			Variants:          variants,
			CoverageAvailable: resp.CoverageAvailable,
			PartialSearch:     resp.PartialSearch,
		}, nil
	}
}

// routeGoalRequest passes the chosen profile on as it is. The assistant asks
// only for round trips.
func routeGoalRequest(req agenttools.RouteGoalSuggestionRequest) handler.RouteSuggestionRequest {
	return handler.RouteSuggestionRequest{
		Start:              [2]float64{req.StartLng, req.StartLat},
		RoundTrip:          true,
		TargetDistanceM:    req.TargetDistanceM,
		SportType:          req.SportType,
		SubType:            req.SubType,
		Modifiers:          &req.Modifiers,
		StoredProfile:      req.Profile,
		SurfaceTendency:    req.SurfaceTendency,
		MaxSacScale:        req.MaxSacScale,
		MaxMtbScale:        req.MaxMtbScale,
		TargetAscentM:      req.TargetAscentM,
		AscentTolerancePct: req.AscentTolerancePct,
		MaxVariants:        &req.MaxVariants,
	}
}

// routeGoalVariant returns a suggested loop as the assistant gets it. Its length is
// the one that counts for the target distance.
func routeGoalVariant(suggestion handler.RouteSuggestion) map[string]any {
	return map[string]any{
		"variant":                  suggestion.Variant,
		"profile":                  suggestion.Profile,
		"via_point":                suggestion.ViaPoint,
		"variant_id":               suggestion.VariantID,
		"variant_label_key":        suggestion.VariantLabelKey,
		"distance_m":               suggestion.TotalDistanceM,
		"ascent_m":                 suggestion.AscentM,
		"descent_m":                suggestion.DescentM,
		"loop_quality":             suggestion.LoopQuality,
		"overlap_pct":              suggestion.OverlapPct,
		"distance_target_achieved": suggestion.DistanceTargetAchieved,
		"ascent_target_achieved":   suggestion.AscentTargetAchieved,
		"forest_pct":               suggestion.ForestPct,
		"protected_pct":            suggestion.ProtectedPct,
		"variant_descriptors":      suggestion.Descriptors,
		"summits_passed":           suggestion.SummitsPassed,
		"geojson":                  suggestion.GeoJSON,
		"elevation_profile":        suggestion.ElevationProfile,
		"is_fallback":              suggestion.IsFallback,
		"same_way_back":            suggestion.SameWayBack,
		"saveable":                 false,
		"preview_token":            nil,
	}
}
