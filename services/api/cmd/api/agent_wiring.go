package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	agenttools "github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func wireAgent(h *handler.Handler, cfg *config.Config) {
	db := h.DB
	confirmMgr := agent.NewConfirmationManagerWithPool(db.Pool, 5*time.Minute)
	shutdown.Go("agent-confirmation-gc", confirmMgr.RunGC)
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
		MLBaseURL:          cfg.MLServiceURL,
		BRouterURL:         cfg.BRouterURL,
		BRouterSegmentsDir: cfg.BRouterSegmentsDir,
		BRouterProfilesDir: cfg.BRouterProfilesDir,
		DEMDataDir:         cfg.DEMDataDir,
		RoutingGraphPath:   cfg.RoutingGraphPath,
		RoutingTilesDir:    filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "tiles"),
		CoverageBaseDir:    filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage"),
		InternalSecret:     cfg.MLCallbackSecret,
		LLM:                llmResolver,
		SQLAgent:           agent.NewSQLAgent(db),
		Audit:              agent.NewAuditWriter(db),
		Confirm:            confirmMgr,
		Access:             assistantAccess(db),
	}
	chatTrustStore := agent.NewPostgresTrustStore(db)
	chatAgent := agent.New(agent.Config{
		DB:             db,
		LLMResolver:    llmResolver,
		ProfileStore:   db,
		Skills:         agentSkills,
		Tools:          agenttools.NewAgentToolRuntime(agenttools.NewGateway(toolRegistry, toolDeps)),
		DefaultProfile: "auto",
		TrustStore:     chatTrustStore,
	})

	h.Confirm = confirmMgr
	h.Agent = chatAgent
	h.WriteTrust = chatTrustStore
	h.LLMResolver = llmResolver

	// Agent tools see the same capabilities as the HTTP gate, including the
	// routing features of the unified router attached to h below. The provider
	// is only called per request, after startup wiring is complete.
	toolDeps.CapabilityProvider = h.RuntimeCapabilities
	toolDeps.RouteGoalSuggester = routeGoalSuggester(h)
}

// assistantAccess reads the rights of the assistant from the user's chat
// settings, which decide about writes and the text of documents. All data
// areas are readable.
func assistantAccess(db *database.DB) agent.AccessLoader {
	return func(ctx context.Context, userID string) (*agent.AccessSettings, error) {
		prefs, err := db.GetChatPrefs(ctx, userID)
		if err != nil {
			return nil, err
		}
		settings := agent.DefaultAccessSettings()
		if prefs.ExposeDocumentExtractedData {
			settings.ReadScopes = append(settings.ReadScopes, agent.ScopeDocumentsText)
		}
		settings.WriteEnabled = prefs.ChatWriteToolsEnabled
		settings.AllowedWriteTools = prefs.ChatAllowedWriteTools
		return &settings, nil
	}
}

func routeGoalSuggester(h *handler.Handler) agenttools.RouteGoalSuggester {
	return func(ctx context.Context, userID string, req agenttools.RouteGoalSuggestionRequest) (agenttools.RouteGoalSuggestionResponse, error) {
		routeReq := handler.RouteSuggestionRequest{
			Start:                [2]float64{req.StartLng, req.StartLat},
			RoundTrip:            req.RoundTrip,
			TargetDistanceM:      req.TargetDistanceM,
			SportType:            req.SportType,
			SubType:              req.SubType,
			Profile:              req.Profile,
			ProfileSportOverride: req.ProfileSportOverride,
			SurfaceTendency:      req.SurfaceTendency,
			MaxSacScale:          req.MaxSacScale,
			MaxMtbScale:          req.MaxMtbScale,
			TargetAscentM:        req.TargetAscentM,
			AscentTolerancePct:   req.AscentTolerancePct,
			MaxVariants:          req.MaxVariants,
		}
		if req.Modifiers.IsElectric != nil || req.Modifiers.IsIndoor != nil || req.Modifiers.IsVirtual != nil || req.Modifiers.IsCommute != nil {
			routeReq.Modifiers = &sport.ModifierFilters{
				IsElectric: req.Modifiers.IsElectric,
				IsIndoor:   req.Modifiers.IsIndoor,
				IsVirtual:  req.Modifiers.IsVirtual,
				IsCommute:  req.Modifiers.IsCommute,
			}
		}
		if len(req.LandscapePrefs) > 0 {
			routeReq.LandscapePrefs = &handler.LandscapePreferences{
				Forest:     req.LandscapePrefs["forest"],
				Water:      req.LandscapePrefs["water"],
				Protected:  req.LandscapePrefs["protected"],
				LowNoise:   req.LandscapePrefs["low_noise"],
				LowTraffic: req.LandscapePrefs["low_traffic"],
			}
		}
		resp, err := h.SuggestRoutesForUser(ctx, userID, routeReq)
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
		"saveable":                 false,
		"preview_token":            nil,
	}
}
