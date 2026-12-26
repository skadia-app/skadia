package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountPublicRoutes registers the routes that answer without a sign-in: the
// probes, the public reads and the export downloads. Routes behind
// optionalJWTAuth check credentials when the request carries some.
func mountPublicRoutes(r chi.Router, optionalJWTAuth func(http.Handler) http.Handler, authHandler *auth.Handler, h *handler.Handler) {
	// Probe endpoints — outside /api/ prefix, accessed directly by container healthchecks
	r.Get("/livez", h.Livez)
	r.Get("/readyz", h.Readyz)
	r.Get("/healthz", h.Healthz)
	r.Get("/health", h.Healthz) // backwards compat alias
	r.Get("/api/v1/sports/taxonomy", h.GetSportsTaxonomy)
	r.With(optionalJWTAuth).Get("/api/v1/route-publications", h.ListRoutePublications)
	r.With(optionalJWTAuth).Get("/api/v1/segments", h.ListSegments)
	r.With(optionalJWTAuth).Post("/api/v1/segments/export", h.ExportSegments)
	r.With(optionalJWTAuth).Get("/api/v1/segments/{id}", h.GetSegment)
	r.With(optionalJWTAuth).Get("/api/v1/segments/{id}/leaderboard", h.GetSegmentLeaderboard)
	r.With(optionalJWTAuth).Get("/api/v1/segments/{id}/versions", h.GetSegmentVersions)
	r.With(optionalJWTAuth).Get("/api/v1/segments/{id}/export", h.ExportSegment)
	r.With(optionalJWTAuth).Get("/api/v1/target-places", h.ListTargetPlaces)
	r.With(optionalJWTAuth).Get("/api/v1/target-places/{id}", h.GetTargetPlace)
	r.With(optionalJWTAuth).Get("/api/v1/target-regions", h.ListTargetRegions)
	r.With(optionalJWTAuth).Get("/api/v1/target-regions/{id}", h.GetTargetRegion)
	r.With(optionalJWTAuth).Get("/api/v1/target-collections", h.ListTargetCollections)
	r.With(optionalJWTAuth).Get("/api/v1/target-collections/{id}", h.GetTargetCollection)
	r.With(optionalJWTAuth).Get("/api/v1/target-overlays/summary", h.GetTargetOverlaySummary)
	r.With(optionalJWTAuth).Get("/api/v1/target-overlays/observations", h.ListTargetObservations)
	r.With(optionalJWTAuth).Get("/api/v1/target-overlays/reports", h.ListTargetReports)
	r.With(optionalJWTAuth).Get("/api/v1/target-overlays/reports/{id}", h.GetTargetReport)
	r.With(optionalJWTAuth).Get("/api/v1/target-overlays/content", h.ListTargetUserContent)
	// Public — no jwtAuth (sister of /sports/taxonomy; frontend fetches before login).
	r.Get("/api/v1/system-layers/keys", h.GetSystemLayerKeys)
	r.Get("/api/v1/downloads/gdpr/data-export/{jobID}/manifest", authHandler.DataExportDownloadManifest)
	r.Get("/api/v1/downloads/gdpr/data-export/{jobID}/parts/{partName}", authHandler.DataExportDownloadPart)
}

// mountInternalRoutes registers the service-to-service routes. They have no
// JWT auth.
func mountInternalRoutes(r chi.Router, authRL *middleware.RateLimiter, h *handler.Handler) {
	r.Get("/internal/coverage/query", h.QueryCoverage)
	// ML service callback: authenticated via X-ML-Callback-Secret header, not JWT.
	r.Post("/api/v1/internal/ml-callback", h.HandleMLCallback)
	aiBrokerRateLimit := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := middleware.ClientIP(r)
			if !authRL.Allow("ai-broker:"+ip, 60.0/60, 30) {
				http.Error(w, `{"error":"too_many_requests"}`, http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	r.With(aiBrokerRateLimit).Get("/internal/ai-broker/roles", h.HandleAIBrokerRoleStatus)
	r.With(aiBrokerRateLimit).Post("/internal/ai-broker/chat", h.HandleAIBrokerChat)
}
