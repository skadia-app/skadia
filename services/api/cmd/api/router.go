package main

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// buildRouter constructs the full live HTTP router (used by startup and contract tests).
func buildRouter(
	cfg *config.Config,
	db *database.DB,
	settingsStore *settings.SettingsStore,
	authRL *middleware.RateLimiter,
	authHandler *auth.Handler,
	h *handler.Handler,
	analyticsHandler *analyticshandler.Handler,
	shutdownCtx context.Context,
) chi.Router {
	r := chi.NewRouter()
	mountAPIRoutes(r, cfg, db, settingsStore, authRL, authHandler, h, analyticsHandler, shutdownCtx)
	return r
}

func mountAPIRoutes(
	r chi.Router,
	cfg *config.Config,
	db *database.DB,
	settingsStore *settings.SettingsStore,
	authRL *middleware.RateLimiter,
	authHandler *auth.Handler,
	h *handler.Handler,
	analyticsHandler *analyticshandler.Handler,
	shutdownCtx context.Context,
) {
	// This private preference must not be cached even when authentication or
	// the API-key scope gate rejects the request before its handler is reached.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/settings/map-viewport" {
				w.Header().Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Use(middleware.TrustedProxyRealIP(cfg.TrustedProxyCIDRs))
	r.Use(middleware.SecurityHeaders(settingsStore.AppURLIsHTTPS))

	// CSRF protection via Fetch Metadata (Go 1.26 net/http)
	csrf := http.NewCrossOriginProtection()
	r.Use(func(next http.Handler) http.Handler { return csrf.Handler(next) })

	r.Use(middleware.Logger)
	r.Use(chimiddleware.Recoverer)

	// Single shared authenticator instance for JWTs and scoped personal API keys.
	authMW := middleware.NewAuthMiddleware(cfg.JWTSecretBytes, db, settingsStore, authRL, shutdownCtx)
	apiScopeEnforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())
	// Without a Service the job handlers use the installed engine
	// (tasks.Default()), looked up per request.
	tasksAdmin := &handler.TasksAdminHandler{}
	if db != nil {
		// Not a typed nil: without a database the route answers 503.
		tasksAdmin.DBJobs = db
	}
	tasksUser := &handler.TasksUserHandler{}
	geodataH := h.Geodata
	if geodataH == nil {
		// Without the geodata wiring (tests, tools) the routes exist and
		// answer 503.
		geodataH = &handler.GeodataHandler{}
	}

	optionalJWTAuth := func(next http.Handler) http.Handler {
		passwordGate := middleware.RequirePasswordChanged()
		if cfg.DevAuth {
			return middleware.DevAuthMiddleware(passwordGate(next))
		}
		protectedChain := authMW.Middleware(passwordGate(apiScopeEnforcer.Middleware(next)))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cred, err := middleware.ExtractAuthCredential(r)
			if err != nil {
				// Malformed, duplicate, or conflicting credentials must fail with 401
				// rather than silently downgrading to anonymous.
				protectedChain.ServeHTTP(w, r)
				return
			}
			if cred.Kind != middleware.AuthCredentialNone {
				protectedChain.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	// Public routes (no authentication required)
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
	r.Route("/api/v1/auth", func(r chi.Router) {
		// Go-native auth endpoints
		r.With(middleware.RateLimitWebSession(authRL, "config")).Get("/config", authHandler.AuthConfig)

		r.With(middleware.RateLimitRegister(authRL)).
			Post("/register", authHandler.Register)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/verify-email", authHandler.VerifyEmail)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/resend-verification-email", authHandler.ResendVerificationByEmail)
		r.With(middleware.RateLimitForgotPW(authRL)).
			Post("/forgot-password", authHandler.ForgotPassword)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/reset-password", authHandler.ResetPassword)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/confirm-email-change", authHandler.ConfirmEmailChange)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/cancel-deletion", authHandler.CancelDeletion)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/exchange-code", authHandler.ExchangeCode)
		r.With(middleware.RateLimitLoginByIP(authRL)).
			Post("/login", authHandler.Login) // POST coexists with old GET

		r.With(middleware.RateLimitGeneric(authRL)).
			Get("/social/{provider}", authHandler.SocialLogin)
		r.With(middleware.RateLimitGeneric(authRL)).
			Get("/social/{provider}/callback", authHandler.SocialCallback)

		// Web session management (cookie-based)
		r.With(middleware.RateLimitWebSession(authRL, "refresh")).Post("/refresh", authHandler.Refresh)
		r.With(middleware.RateLimitWebSession(authRL, "logout")).Post("/logout", authHandler.Logout)

		// Mobile (Go-native)
		r.With(middleware.RateLimitLoginByIP(authRL)).
			Post("/mobile/login", authHandler.MobileLogin)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/mobile/refresh", authHandler.MobileRefresh)
		r.With(middleware.RateLimitGeneric(authRL)).
			Post("/mobile/exchange", authHandler.MobileExchange)
		r.With(middleware.RateLimitGeneric(authRL)).Post("/mobile/logout", authHandler.MobileLogout)

		// ── Authenticated auth routes (Session JWT only — API keys rejected with 403) ──
		r.Group(func(r chi.Router) {
			if cfg.DevAuth {
				r.Use(middleware.DevAuthMiddleware)
			} else {
				r.Use(authMW.JWTOnlyMiddleware)
			}
			r.Use(middleware.RequirePasswordChanged())

			r.With(middleware.RateLimitChangePassword(authRL)).
				Post("/change-password", authHandler.ChangePassword)
			r.With(middleware.RateLimitGeneric(authRL)).
				Get("/sessions", authHandler.ListMySessions)
			r.With(middleware.RateLimitGeneric(authRL)).
				Post("/sessions/{familyId}/revoke", authHandler.RevokeSession)
			r.With(middleware.RateLimitPerUser(authRL, "apikey-list:", 60.0/60, 20)).
				Get("/api-keys", authHandler.ListMyAPIKeys)
			r.With(middleware.RateLimitPerUser(authRL, "apikey-create:", 10.0/3600, 5)).
				Post("/api-keys", authHandler.CreateMyAPIKey)
			r.With(middleware.RateLimitPerUser(authRL, "apikey-revoke:", 30.0/60, 10)).
				Delete("/api-keys/{id}", authHandler.RevokeMyAPIKey)
			r.Post("/link/{provider}", authHandler.LinkSocialAccount)
			r.Delete("/link/{provider}", authHandler.UnlinkSocialAccount)
			r.With(middleware.RateLimitPerUser(authRL, "resend:", 3.0/3600, 3)).
				Post("/resend-verification", authHandler.ResendVerification)
			r.With(middleware.RateLimitGeneric(authRL)).
				With(middleware.RateLimitPerUser(authRL, "change-email:", 3.0/3600, 3)).
				Post("/change-email", authHandler.ChangeEmail)
			r.With(middleware.RateLimitGeneric(authRL)).
				Delete("/account", authHandler.DeleteAccount)
			r.With(middleware.RateLimitPerUser(authRL, "export:", 1.0/300, 1)).
				Post("/data-export", authHandler.DataExport)
			r.With(middleware.RateLimitPerUser(authRL, "export-latest:", 60.0/60, 10)).
				Get("/data-export/latest", authHandler.DataExportLatest)
			r.With(middleware.RateLimitPerUser(authRL, "export-status:", 60.0/60, 10)).
				Get("/data-export/{jobID}", authHandler.DataExportStatus)
			r.With(middleware.RateLimitPerUser(authRL, "export-download-session:", 6.0/60, 3)).
				Post("/data-export/{jobID}/download-session", authHandler.DataExportDownloadSession)
			r.Get("/data-export/{jobID}/download", authHandler.DataExportDownload)
			r.With(middleware.RateLimitPerUser(authRL, "import:", 1.0/300, 1)).
				Post("/data-import", authHandler.DataImport)
			r.With(middleware.RateLimitPerUser(authRL, "import-multipart:", 1.0/300, 1)).
				Post("/data-import/multipart", authHandler.DataImportMultipartCreate)
			r.With(middleware.RateLimitPerUser(authRL, "import-part:", 120.0/60, 4)).
				Post("/data-import/{jobID}/parts/{partName}", authHandler.DataImportMultipartPart)
			r.With(middleware.RateLimitPerUser(authRL, "import-start:", 10.0/60, 2)).
				Post("/data-import/{jobID}/start", authHandler.DataImportMultipartStart)
			r.With(middleware.RateLimitPerUser(authRL, "import-cancel:", 10.0/60, 2)).
				Post("/data-import/{jobID}/cancel", authHandler.DataImportMultipartCancel)
			r.With(middleware.RateLimitPerUser(authRL, "import-status:", 60.0/60, 10)).
				Get("/data-import/{jobID}", authHandler.DataImportStatus)
		})
	})

	// Internal routes (no JWT auth — service-to-service only, network-level access control)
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

	// Protected routes
	r.Group(func(r chi.Router) {
		if cfg.DevAuth {
			slog.Warn("DEV_AUTH enabled – using fixed dev user ID, NOT for production")
			r.Use(middleware.DevAuthMiddleware)
		} else {
			r.Use(authMW.Middleware)
			slog.Info("JWT auth enabled", "hs256", cfg.JWTSecret != "")
		}

		r.Use(middleware.RequirePasswordChanged())
		r.Use(apiScopeEnforcer.Middleware)
		metricsHandler := observability.NewMetricsHandler(prometheus.DefaultGatherer)
		mountMetricsRoute(r, metricsHandler)

		r.Route("/api/v1", func(r chi.Router) {
			// ── Admin routes (RequireAdmin) ──
			r.Route("/admin", func(r chi.Router) {
				r.Use(middleware.RequireAdmin())

				// Backfill / batch operations
				r.Post("/backfill-heatmap", h.BackfillHeatmap)
				r.Post("/backfill-heatmap-points", h.BackfillHeatmap)
				r.Post("/backfill-weather", h.BackfillWeather)
				r.Post("/backfill-enrichment", h.BackfillEnrichment)
				r.Post("/backfill-sunrise-sunset", h.BackfillSunriseSunset)
				r.Post("/backfill-timezones", h.BackfillTimezones)
				r.Post("/backfill-activity-enrichments", h.AdminBackfillActivityEnrichments)
				r.Post("/backfill-activity-countries", h.AdminBackfillActivityCountries)
				r.Post("/phash-backfill", h.StartPhashBackfill)
				r.Post("/backfill-developer-apps", h.BackfillDeveloperApps)
				r.Post("/backfill-developer-field-columns", h.BackfillDeveloperFieldColumns)
				r.Post("/detect-max-hr", h.DetectMaxHR)
				// Former paths of the bulk recompute; the same handlers as
				// the user routes, acting for the calling admin.
				r.Post("/activities/recompute-all", h.RecomputeAllActivities)
				r.Get("/activities/recompute-status", h.RecomputeStatus)
				r.Post("/recompute-tss", h.RecomputeAllTSS)

				// OSM
				r.Get("/osm-status", h.GetOSMStatus)
				r.Get("/osm-regions/status", h.GetOSMRegionStatus)
				r.Get("/osm-disk-usage", h.GetOSMDiskUsage)
				r.Post("/osm-import/retry-enrichment", h.RetryOSMEnrichment)

				// Geodata areas: catalogue, areas, plan, storage, defaults
				geodataH.Routes(r)

				// DEM
				r.Get("/dem-status", h.GetDEMStatus)
				r.Get("/dem/status", h.GetDEMRegionStatus)
				r.Post("/dem/import", h.ImportDEM)

				// Background jobs: catalogue, schedules, runs, workers, settings
				tasksAdmin.Routes(r)

				// Routing infrastructure
				r.Get("/routing/vf-encoding-coverage", h.GetVfEncodingCoverage)
				r.Put("/routing/cache-budget", h.SetCacheBudget)
				r.Post("/routing/brouter-profiles", h.HandleUploadBrouterProfile)
				r.Delete("/routing/brouter-profiles/{name}", h.HandleDeleteBrouterProfile)

				// LLM config (system-level)
				r.Get("/llm-config", h.GetLLMConfig)
				r.Put("/llm-config/{role}", h.PutLLMConfigRole)
				r.Patch("/llm-config/{role}/eval-waiver", h.PatchLLMConfigEvalWaiver)
				r.Post("/llm-config/{role}/eval", h.PostLLMConfigEval)
				r.Delete("/llm-config/{role}/model-evals", h.DeleteLLMModelEval)
				r.Get("/llm-config/models", h.GetLLMModels)
				r.Get("/llm-config/max-auto-confirm-level", h.GetAdminChatWriteTrustLimit)
				r.Put("/llm-config/max-auto-confirm-level", h.PutAdminChatWriteTrustLimit)
				r.Post("/llm-config/models", h.PostLLMModels)
				r.Post("/llm-config/test", h.TestLLMConnection)

				// Best efforts batch operations
				r.Post("/best-efforts/recalc-all", h.RecalcAllUsersBestEfforts)

				// Stream timestamp deduplication maintenance
				r.Post("/streams/dedup/dry-run", h.AdminStreamDedupDryRun)
				r.Post("/streams/dedup/apply", h.AdminStreamDedupApply)
				r.Get("/streams/dedup/latest", h.GetAdminStreamDedupLatest)
				r.Get("/streams/dedup/{jobID}", h.GetAdminStreamDedupJob)

				// System diagnostics
				r.Get("/system-status", h.GetAdminSystemStatus)
				r.Get("/system-status/export", h.GetAdminSystemStatusExport)

				// ShadowFS dashboard & reconciliation
				r.Get("/storage", h.StorageDashboard)
				r.Post("/storage/reconcile", h.StartReconciliation)
				r.Post("/storage/backfill-thumbnails", h.BackfillThumbnails)
				r.Post("/storage/backfill-meta", h.BackfillMetaSidecars)

				// Photo batch operations
				r.Post("/photos/recompute-previews", h.RecomputePhotoPreviews)
				r.Post("/photos/recompute-thumbnails", h.RecomputePhotoThumbnails)
				r.Post("/photos/recompute-embeddings", h.RecomputePhotoEmbeddings)

				// User management
				r.Get("/users", authHandler.AdminListUsers)
				r.Post("/users", authHandler.AdminCreateUser)
				r.Post("/users/{id}/activate", authHandler.AdminActivateUser)
				r.Post("/users/{id}/deactivate", authHandler.AdminDeactivateUser)
				r.Post("/users/{id}/reset-password", authHandler.AdminResetPassword)
				r.Get("/users/{id}/sessions", authHandler.AdminListUserSessions)
				r.Post("/users/{id}/revoke-sessions", authHandler.AdminRevokeUserSessions)
				r.Get("/users/{id}/api-keys", authHandler.AdminListUserAPIKeys)
				r.Delete("/users/{id}/api-keys/{keyId}", authHandler.AdminRevokeUserAPIKey)
				r.Post("/users/{id}/revoke-api-keys", authHandler.AdminRevokeAllUserAPIKeys)
				r.Post("/users/{id}/hotfolder", h.AdminToggleUserHotfolder)
				r.Post("/users/{id}/set-admin", authHandler.AdminSetUserAdmin)
				r.Delete("/users/{id}", authHandler.AdminDeleteUser)
				r.Get("/audit-log", authHandler.AdminAuditLog)
				r.Post("/users/{id}/restore", authHandler.AdminRestoreUser)

				// Server settings
				r.Get("/settings", h.AdminGetSettings)
				r.Put("/settings", h.AdminPutSettings)
				r.Post("/settings/reload", h.AdminReloadSettings)
				r.Post("/settings/test-email", h.AdminTestEmail)
				r.Get("/email/templates", h.AdminListEmailTemplates)
				r.Get("/email/templates/{key}", h.AdminGetEmailTemplate)
				r.Put("/email/templates/{key}", h.AdminPutEmailTemplate)
				r.Post("/email/templates/{key}/preview", h.AdminPreviewEmailTemplate)
				r.Post("/email/templates/{key}/test", h.AdminTestEmailTemplate)
				r.Delete("/email/templates/{key}", h.AdminResetEmailTemplate)

				// Library admin settings
				r.Get("/library-settings", h.GetAdminLibrarySettings)
				r.Put("/library-settings", h.UpdateAdminLibrarySettings)
				r.Get("/users/{id}/library-dir", h.GetAdminUserLibraryDir)
				r.Put("/users/{id}/library-dir", h.UpdateAdminUserLibraryDir)
				r.Post("/users/{id}/files/{type}/rename-execute", h.PostAdminRenameUser)
				r.Post("/rename-execute-bulk", h.PostAdminRenameBulk)

				// Map layers — admin CRUD + system layer visibility.
				// Admin GET includes disabled rows; the public GET (below) filters them out.
				r.Get("/map-layers", h.GetAdminMapLayers)
				r.Post("/map-layers", h.CreateMapLayer)
				r.Patch("/map-layers/{id}", h.PatchMapLayer)
				r.Delete("/map-layers/{id}", h.DeleteMapLayer)
				r.Post("/map-layers/sort", h.BulkSortMapLayers)
				r.Patch("/system-layer-visibility/{key}", h.PatchSystemLayerVisibility)
			})

			// ── Regular authenticated routes ──
			r.Post("/activities/upload", h.Upload)
			r.Post("/activities/manual", h.CreateManualActivity)
			r.Post("/activities/group", h.GroupActivities)
			r.Post("/activities/re-enrich", h.ReEnrichActivities)
			r.Get("/jobs/active", h.ListActiveJobs)
			r.Get("/jobs/stream", h.StreamJobProgress)
			r.Get("/value-jobs/{id}", h.GetValueJob)
			r.With(middleware.RateLimitPerUserProblem(authRL, "value-job-cancel:", 20.0/60, 5)).
				Post("/value-jobs/{id}/cancel", h.CancelValueJob)
			r.Get("/activities/sport-type-stats", h.GetSportTypeStats)
			r.Get("/activities", h.ListActivities)
			r.Post("/activities/track-previews", h.GetTrackPreviews)
			r.Post("/activities/export-zip", h.ExportActivitiesZip)
			r.With(middleware.RateLimitPerUserProblem(authRL, "value-bulk:", 10.0/60, 3)).
				Post("/activities/value-decisions/bulk", h.BulkValueDecisions)
			r.With(middleware.RateLimitPerUserProblem(authRL, "value-check-start:", 10.0/60, 3)).
				Post("/activities/value-check", h.StartValueCheckRun)
			r.Get("/activities/{id}", h.GetActivity)
			r.Patch("/activities/{id}", h.UpdateActivity)
			r.Delete("/activities/{id}", h.DeleteActivity)
			r.Post("/activities/{id}/gear-assignments", h.AddActivityGearAssignment)
			r.Delete("/activities/{id}/gear-assignments/{assignmentID}", h.RemoveActivityGearAssignment)
			r.Delete("/activities", h.DeleteActivities)
			r.Post("/activities/{id}/recompute", h.RecomputeActivity)
			// Bulk recompute of the caller's activities (a scheduled job).
			r.Post("/activities/recompute-all", h.RecomputeAllActivities)
			r.Get("/activities/recompute-status", h.RecomputeStatus)
			r.Patch("/activities/{id}/resolve-sport-conflict", h.ResolveSportConflict)
			r.Post("/activities/{id}/correct-elevation", h.CorrectActivityElevation)
			r.Post("/activities/{id}/reset-elevation", h.ResetActivityElevation)
			r.Post("/activities/{id}/correct-distance", h.CorrectActivityDistance)
			r.Post("/activities/{id}/reset-distance", h.ResetActivityDistance)
			r.Put("/activities/{id}/value-decisions/{metric}", h.PutActivityValueDecision)
			r.Delete("/activities/{id}/value-decisions/{metric}", h.DeleteActivityValueDecision)
			r.Post("/activities/{id}/value-decisions/{metric}/acknowledge", h.AcknowledgeActivityValueDecision)
			r.Post("/activities/{id}/value-decisions/{metric}/revert", h.RevertActivityValueDecision)
			r.Delete("/activities/{id}/value-decisions/{metric}/transition", h.DismissActivityValueTransition)
			r.Get("/activities/{id}/value-check", h.GetActivityValueCheck)
			r.Get("/activities/{id}/value-check/status", h.GetActivityValueCheckStatus)
			r.Get("/activities/{id}/value-check/open-parts", h.GetActivityValueCheckOpenParts)
			r.Get("/activities/{id}/streams", h.GetStreams)
			r.Get("/activities/{id}/track", h.GetActivityTrack)
			r.Get("/activities/{id}/developer-fields", h.GetActivityDeveloperFields)
			r.Get("/activities/{id}/sensors", h.GetSensors)
			r.Get("/activities/{id}/laps", h.GetLaps)
			r.Get("/activities/{id}/splits", h.GetSplits)
			r.Patch("/activities/{id}/splits/{splitId}", h.PatchSplit)
			r.Get("/activities/{id}/lengths", h.GetLengths)
			r.Get("/activities/{id}/climbs", h.GetActivityClimbs)
			r.Get("/activities/{id}/climb-pro", h.GetClimbProEvents)
			r.Get("/activities/{id}/intervals", h.GetActivityIntervals)
			r.Get("/activities/{id}/export", h.ExportActivity)
			r.Get("/activities/{id}/fusion-candidates", h.GetFusionCandidates)
			r.Get("/activities/{id}/zone-distribution", h.GetZoneDistribution)
			r.Get("/activities/{id}/children", h.GetChildActivities)
			r.Get("/activities/{id}/combined-track", h.GetCombinedTrack)
			r.Delete("/activities/{id}/group", h.UngroupActivities)
			r.Get("/activities/{id}/events", h.HandleGetActivityEvents)
			r.Get("/activities/{id}/sets", h.HandleGetActivitySets)
			r.Get("/activities/{id}/jumps", h.HandleGetActivityJumps)
			r.Get("/activities/{id}/hr-data", h.HandleGetActivityHrData)
			r.Get("/activities/{id}/segment-laps", h.HandleGetActivitySegmentLaps)
			r.Get("/activities/{id}/dive", h.GetActivityDiveInfo)
			r.Get("/activities/{id}/health-context", h.GetActivityHealthContext)
			r.Get("/activities/{id}/best-efforts", h.GetActivityBestEfforts)

			// Tile proxy — authenticates and enforces per-user heatmap isolation
			r.Get("/tiles/*", h.ProxyMartinTile)

			// Coverage overlays of the map
			r.Get("/coverage/info", h.CoverageBuildInfo)
			r.Get("/coverage/tiles/*", h.CoverageTile)

			// Training Zones
			r.Get("/training-zones", h.GetTrainingZonesAll)
			r.Put("/training-zones", h.UpdateTrainingZones)

			// Best Efforts
			r.Get("/personal-records", h.GetBestEffortRecords)
			r.Get("/personal-records/history", h.GetPRHistory)
			r.Get("/best-effort-exclusions", h.GetBestEffortExclusions)
			r.Post("/best-effort-exclusions", h.AddBestEffortExclusion)
			r.Delete("/best-effort-exclusions/{activityID}/{category}", h.RemoveBestEffortExclusion)
			r.Post("/best-efforts/recalc", h.RecalcBestEfforts)

			r.Get("/workouts", h.HandleListWorkouts)
			r.Get("/workouts/{id}", h.HandleGetWorkout)
			r.Get("/stats/pmc", h.GetPMC)
			r.Get("/stats/power-curve", h.GetPowerCurve)

			r.Get("/privacy-zones", h.ListPrivacyZones)
			r.Post("/privacy-zones", h.CreatePrivacyZone)
			r.Put("/privacy-zones/{id}", h.UpdatePrivacyZone)
			r.Delete("/privacy-zones/{id}", h.DeletePrivacyZone)

			r.Post("/automation-rules/commute", h.CreateOrExtendCommuteRule)

			r.Get("/settings/hotfolder", h.GetHotfolderSettings)
			r.Put("/settings/hotfolder", h.UpdateHotfolderSettings)

			// Compat shims: read/write user_file_schemas (legacy column dropped).
			// Kept registered for existing API clients; the deprecation notice
			// on the handlers points new callers at the replacement routes.
			r.Get("/settings/shadow-fs", h.GetShadowFSSettingsCompat)
			r.Put("/settings/shadow-fs", h.UpdateShadowFSSettingsCompat)
			r.Post("/shadow-fs/preview-rename", h.PreviewRename)
			r.Post("/shadow-fs/execute-rename", h.ExecuteRename)
			r.Get("/imports", h.GetImports)

			r.Get("/activities/{id}/geo-tags", h.GetGeoTags)
			r.Get("/activities/{id}/track-summary", h.ActivityTrackSummary)
			r.Get("/activities/{id}/enrichment-status", h.GetEnrichmentStatus)

			// User-triggered enrichment backfills (non-admin, user-scoped).
			r.Get("/enrichment/geocoding-gap", h.GeocodingGap)
			r.Post("/enrichment/geocoding-backfill", h.GeocodingBackfill)

			r.Get("/tags", h.ListTags)
			r.Post("/tags", h.CreateTag)
			r.Patch("/tags/{id}", h.UpdateTag)
			r.Delete("/tags/{id}", h.DeleteTag)
			r.Get("/tags/{id}/delete-impact", h.GetTagDeleteImpact)
			r.Post("/tags/seed-defaults", h.SeedDefaultTags)
			r.Delete("/tags/orphan", h.DeleteOrphanTag)
			r.Get("/tags/{id}/activities", h.GetTagActivities)
			r.Post("/tags/{id}/assign-activities", h.AssignActivitiesToTag)
			r.Delete("/tags/{id}/activities", h.UnassignActivitiesFromTag)
			r.Get("/tags/{id}/merge-preview", h.GetTagMergePreview)
			r.Post("/tags/{id}/merge", h.MergeTag)
			r.Post("/tags/{id}/sync-location", h.SyncTagLocation)
			r.Get("/tags/{id}/cover", h.ServeTagCover)
			r.Post("/tags/{id}/cover-image", h.UploadTagCoverImage)
			r.Delete("/tags/{id}/cover-image", h.ClearTagCoverImage)

			r.Get("/me", h.GetMe)
			r.Patch("/me", h.UpdateMe)

			r.Get("/settings/limits", h.GetSettingsLimits)

			r.With(middleware.RequireSessionJWT()).Get("/settings/map-viewport", h.GetMapViewport)
			r.With(middleware.RequireSessionJWT()).Put("/settings/map-viewport", h.PutMapViewport)

			r.Get("/settings/profile", h.GetProfile)
			r.Patch("/settings/profile", h.PatchProfile)

			r.Get("/settings/heatmap", h.GetHeatmapSettings)
			r.Put("/settings/heatmap", h.UpdateHeatmapSettings)
			r.Get("/settings/enrichment", h.GetEnrichmentSettings)
			r.Put("/settings/enrichment", h.UpdateEnrichmentSettings)
			r.Get("/settings/import", h.GetImportSettings)
			r.Put("/settings/import", h.UpdateImportSettings)
			r.Get("/settings/weather", h.GetWeatherSettings)
			r.Patch("/settings/weather", h.UpdateWeatherSettings)

			r.Get("/settings/file-schemas", h.GetFileSchemas)
			r.Get("/settings/file-schemas-context", h.GetFileSchemasContext)
			r.Put("/settings/file-schemas/{type}", h.UpdateFileSchema)
			r.Post("/settings/file-schemas/{type}/rename-preview", h.PreviewFileRename)
			r.Post("/settings/file-schemas/{type}/rename-execute", h.ExecuteFileRename)
			r.Get("/settings/library-dir", h.GetLibraryDir)
			r.Put("/settings/library-dir", h.UpdateLibraryDir)

			r.Get("/capabilities", h.GetCapabilities)
			// The areas this server provides and the caller's area requests,
			// for every signed-in user; not in the API key policy (session
			// only, like /capabilities).
			geodataH.UserRoutes(r)

			r.Get("/gear/schema", h.GetGearSchema)
			r.Get("/gear/workshop", h.GetWorkshop)
			r.Post("/gear/workshop/preview", h.PreviewWorkshop)
			r.Post("/gear/workshop/commit", h.CommitWorkshop)
			r.Get("/gear/summary", h.GetGearSummary)
			r.Get("/gear", h.ListGear)
			r.Post("/gear", h.CreateGear)
			r.Get("/gear/component-presets", h.ListComponentPresets)
			r.Get("/gear/maintenance-alerts", h.GetMaintenanceAlerts)
			r.Get("/gear/pending-review", h.ListPendingReviewGear)
			r.Get("/gear/duplicate-candidates", h.GetGearDuplicateCandidates)
			r.Get("/gear/distinct-pairs", h.ListDistinctGear)
			r.Group(func(r chi.Router) {
				r.Use(handler.RequireRecordIDs)
				r.Post("/gear/workshop/restore-notices/{id}/dismiss", h.DismissWorkshopRestoreNotice)
				r.Put("/gear/{id}/distinct-from/{otherId}", h.KeepGearDistinct)
				r.Delete("/gear/{id}/distinct-from/{otherId}", h.AllowGearDuplicate)
				r.Patch("/gear/{id}/review", h.PatchGearReview)
				r.Get("/gear/{id}/costs", h.GetGearCosts)
				r.Post("/gear/{id}/components/swap", h.SwapComponent)
				r.Get("/gear/{id}", h.GetGear)
				r.Put("/gear/{id}", h.UpdateGear)
				r.Delete("/gear/{id}", h.DeleteGear)
				r.Patch("/gear/{id}/status", h.UpdateGearStatus)
				r.Post("/gear/{id}/merge/preview", h.PreviewGearMerge)
				r.Post("/gear/{id}/merge", h.MergeGear)
				r.Post("/gear/{id}/components", h.CreateComponent)
				r.Post("/gear/{id}/documents", h.UploadGearDocument)
				r.Get("/gear/{id}/documents", h.ListGearDocuments)
				r.Delete("/gear/documents/{docId}", h.DeleteGearDocument)
				r.Get("/gear/documents/{docId}/download", h.DownloadGearDocument)
				r.Get("/gear/{id}/setups", h.ListBikeSetups)
				r.Post("/gear/{id}/setups", h.CreateBikeSetup)
				r.Get("/gear/{id}/chain-rotation", h.GetChainRotation)
				r.Post("/gear/{id}/chain-rotation", h.CreateChainRotation)
				r.Post("/gear/{id}/chain-rotation/swap", h.SwapChain)
				r.Put("/gear/chain-rotation/{id}", h.UpdateChainRotation)
				r.Delete("/gear/chain-rotation/{id}", h.DeleteChainRotation)
				r.Put("/gear/setups/{id}", h.UpdateBikeSetup)
				r.Delete("/gear/setups/{id}", h.DeleteBikeSetup)
				r.Post("/gear/setups/{id}/activate", h.ActivateBikeSetup)
				r.Put("/gear/components/{id}", h.UpdateComponent)
				r.Delete("/gear/components/{id}", h.DeleteComponent)
				r.Post("/gear/components/{id}/remove", h.RemoveComponent)
				r.Patch("/gear/components/{id}/status", h.UpdateComponentStatus)
				r.Post("/gear/components/{id}/transfer", h.TransferComponent)
				r.Get("/gear/components/{id}/history", h.GetComponentHistory)
				r.Get("/gear/components/{id}/services", h.ListServiceEvents)
				r.Post("/gear/components/{id}/services", h.CreateServiceEvent)
				r.Delete("/gear/services/{id}", h.DeleteServiceEvent)
				r.Get("/gear/components/{id}/service-intervals", h.ListServiceIntervals)
				r.Post("/gear/components/{id}/service-intervals", h.CreateServiceInterval)
				r.Put("/gear/service-intervals/{id}", h.UpdateServiceInterval)
				r.Delete("/gear/service-intervals/{id}", h.DeleteServiceInterval)
				r.Post("/gear/components/{id}/documents", h.UploadComponentDocument)
				r.Get("/gear/components/{id}/documents", h.ListComponentDocuments)
			})

			r.Get("/automation-rules", h.ListRules)
			r.Post("/automation-rules", h.CreateRule)
			r.Get("/automation-rules/{id}", h.GetRule)
			r.Put("/automation-rules/{id}", h.UpdateRule)
			r.Put("/automation-rules/{id}/gear-delivery", h.SetGearDelivery)
			r.Delete("/automation-rules/{id}", h.DeleteRule)
			r.Post("/automation-rules/apply", h.ApplyRules)
			r.Post("/automation-rules/{id}/apply", h.ApplySingleRule)

			// The caller's schedules and runs of background jobs (session
			// only: not in the API-key scope policy).
			tasksUser.Routes(r)

			// Map layers — public read (authenticated users)
			r.Get("/map-layers", h.GetMapLayers)

			// Tiles of map layers the browser cannot load itself (session only: not
			// in the API-key scope policy). The limit is counted per process.
			tileRL := middleware.RateLimitPerUserProblem(middleware.NewRateLimiter(shutdownCtx), "map-tile:", 60, 600)
			r.With(tileRL).Get("/map-layers/{id}/tiles/{z}/{x}/{y}", h.GetMapLayerTile)

			// User-managed custom tile-URL layers
			r.Route("/map-layers/user", func(r chi.Router) {
				r.Get("/", h.GetUserMapLayers)
				r.With(tileRL).Get("/{id}/tiles/{z}/{x}/{y}", h.GetUserMapLayerTile)
				rateLimitMapLayerTenMin := func() int {
					v, err := h.Settings.GetInt("library.user_map_layer_rate_limit_per_10min")
					if err != nil {
						return 60
					}
					return v
				}
				r.With(middleware.RateLimitMapLayerWrite(authRL, rateLimitMapLayerTenMin)).Group(func(r chi.Router) {
					r.Post("/", h.CreateUserMapLayer)
					r.Patch("/{id}", h.PatchUserMapLayer)
					r.Delete("/{id}", h.DeleteUserMapLayer)
					r.Post("/sort", h.BulkSortUserMapLayers)
				})
			})

			// Custom Maps
			r.Get("/custom-maps", h.ListCustomMaps)
			r.Post("/custom-maps", h.CreateCustomMap)
			r.Put("/custom-maps/{mapID}", h.UpdateCustomMap)
			r.Delete("/custom-maps/{mapID}", h.DeleteCustomMap)
			r.Get("/custom-maps/{mapID}/markers", h.ListCustomMapMarkers)
			r.Post("/custom-maps/{mapID}/markers", h.CreateCustomMapMarker)
			r.Put("/custom-maps/{mapID}/markers/{markerID}", h.UpdateCustomMapMarker)
			r.Delete("/custom-maps/{mapID}/markers/{markerID}", h.DeleteCustomMapMarker)
			r.Get("/custom-maps/{mapID}/markers/{markerID}/image", h.ServeCustomMapMarkerImage)
			r.Post("/custom-maps/{mapID}/markers/{markerID}/image", h.UploadCustomMapMarkerImage)
			r.Delete("/custom-maps/{mapID}/markers/{markerID}/image", h.ClearCustomMapMarkerImage)

			// Activity Photos
			r.Post("/activities/{id}/photos", h.UploadActivityPhoto)
			r.Get("/activities/{id}/photos", h.ListActivityPhotos)
			r.Patch("/activities/{id}/photos/{photoID}", h.PatchActivityPhotoLocation)
			r.Delete("/activities/{id}/photos/{photoID}", h.DeleteActivityPhoto)
			r.Get("/photos/{photoID}/thumb", h.StreamActivityPhotoThumb)
			r.Get("/photos/{photoID}/full", h.StreamActivityPhotoFull)
			r.Get("/photos/{photoID}/preview", h.StreamActivityPhotoPreview)
			r.Get("/map/photos", h.ListMapPhotos)
			r.Get("/photos", h.ListPhotoFeed)
			r.Get("/photos/search", h.SearchPhotos)
			r.Get("/media/{bucket}/*", h.ServeMedia)
			r.Get("/files/{fileID}", h.ServeFile)

			// Geo
			r.Get("/geo/visited-pois", h.GetVisitedPOIs)
			r.Get("/geo/search", h.SearchAddress)

			// DEM Elevation
			r.Post("/elevation/query", h.QueryElevation)
			r.Post("/elevation/profile", h.ElevationProfile)

			// Entdeckungskarte
			r.Get("/terra-incognita/coverage", h.GetTerraIncognitaCoverage)

			// Summits Collection
			r.Get("/summits/collection", h.GetSummitCollection)
			r.Get("/summits/tile-version", h.GetSummitTileVersion)
			r.Get("/summits/by-name/activities", h.GetSummitActivitiesByName)
			r.Get("/summits/{osm_id}/activities", h.GetSummitActivities)

			// Isochrone
			r.Post("/isochrone", h.Isochrone)

			// Object access scopes
			r.Post("/access-scopes", h.CreateObjectAccessScope)
			r.Get("/access-scopes", h.ListObjectAccessScopes)
			r.Patch("/access-scopes/{id}", h.UpdateObjectAccessScope)

			// Target objects
			r.Post("/target-places", h.CreateTargetPlace)
			r.Patch("/target-places/{id}", h.UpdateTargetPlace)
			r.Delete("/target-places/{id}", h.DeleteTargetPlace)

			r.Post("/target-regions", h.CreateTargetRegion)
			r.Patch("/target-regions/{id}", h.UpdateTargetRegion)
			r.Delete("/target-regions/{id}", h.DeleteTargetRegion)

			r.Post("/target-collections", h.CreateTargetCollection)
			r.Patch("/target-collections/{id}", h.UpdateTargetCollection)
			r.Delete("/target-collections/{id}", h.DeleteTargetCollection)
			r.Post("/target-collections/{id}/members", h.AddTargetCollectionMember)
			r.Patch("/target-collections/{id}/members/{member_id}", h.UpdateTargetCollectionMember)
			r.Delete("/target-collections/{id}/members/{member_id}", h.DeleteTargetCollectionMember)

			r.Post("/target-overlays/reports", h.CreateTargetReport)
			r.Post("/target-overlays/reports/{id}/status", h.AddTargetReportStatus)
			r.Post("/target-overlays/content", h.CreateTargetUserContent)
			r.Delete("/target-overlays/content/{id}", h.DeleteTargetUserContent)

			r.Get("/governance-scopes", h.ListGovernanceScopes)
			r.Post("/governance-scopes", h.CreateGovernanceScope)
			r.Get("/governance-scopes/{id}", h.GetGovernanceScope)
			r.Patch("/governance-scopes/{id}", h.UpdateGovernanceScope)
			r.Post("/governance-scopes/{id}/roles", h.AddGovernanceRole)
			r.Patch("/governance-scopes/{id}/roles/{role_id}", h.UpdateGovernanceRole)
			r.Post("/governance-scopes/{id}/bindings", h.AddGovernanceBinding)
			r.Patch("/governance-scopes/{id}/bindings/{binding_id}", h.UpdateGovernanceBinding)
			r.Get("/governance/effective-targets", h.ListGovernanceEffectiveTargets)

			// Segments
			r.Get("/segment-prs", h.GetSegmentPRs)
			r.Get("/segment-prs/global-top", h.GetGlobalTopSegmentEfforts)
			r.Post("/segments", h.CreateSegment)
			r.Delete("/segments", h.DeleteSegments)
			r.Post("/segments/lap-preview", h.PreviewLapCourse)
			r.Post("/segments/import", h.ImportSegment)
			r.Post("/segments/import-lifts", h.ImportLiftsFromOSM)
			r.With(middleware.RateLimitPerUser(authRL, "segment-enrichment:", 30.0/60, 5)).
				Post("/segments/enrichment-suggest", h.EnrichmentSuggest)
			r.Put("/segments/{id}", h.UpdateSegment)
			r.Delete("/segments/{id}", h.DeleteSegment)
			r.Post("/segments/{id}/recompute", h.RecomputeSegment)
			r.Post("/segments/{id}/publish", h.PublishSegment)
			r.With(middleware.RateLimitPerUser(authRL, "segment-version:", 10.0/60, 3)).
				Patch("/segments/{id}/versions/{version_id}/validity", h.UpdateSegmentVersionValidity)
			r.With(middleware.RateLimitPerUser(authRL, "segment-version:", 10.0/60, 3)).
				Patch("/segments/{id}/versions/{version_id}/geometry", h.UpdateSegmentVersionGeometry)
			r.Get("/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
			r.Get("/segments/{id}/versions/revisions/{revision_id}", h.GetSegmentVersionRevision)
			r.With(middleware.RateLimitPerUser(authRL, "segment-version:", 10.0/60, 3)).
				Post("/segments/{id}/versions/revisions/{revision_id}/rollback", h.RollbackSegmentVersionRevision)
			r.With(middleware.RateLimitPerUser(authRL, "segment-reverse:", 10.0/60, 3)).
				Post("/segments/{id}/reverse", h.ReverseSegment)
			r.Get("/segments/{id}/favorite", h.GetSegmentFavoriteStatus)
			r.Post("/segments/{id}/favorite", h.AddSegmentFavorite)
			r.Delete("/segments/{id}/favorite", h.RemoveSegmentFavorite)
			r.Get("/segments/{id}/performances", h.GetSegmentPerformances)
			r.Get("/activities/{id}/segments", h.GetActivitySegmentEfforts)
			r.Get("/activities/{id}/detected-laps", h.GetActivityDetectedLaps)
			r.Get("/activities/{id}/stops", h.GetActivityStops)
			r.Get("/activities/{id}/lifts/candidates", h.GetLiftCandidates)
			r.Get("/activities/{id}/lift-candidates", h.GetLiftCandidates)
			r.Post("/activities/{id}/lift-candidates/{cid}/confirm", h.ConfirmLiftCandidate)
			r.Patch("/activities/{id}/lift-candidates/{cid}/unconfirm", h.UnconfirmLiftCandidate)
			r.Delete("/activities/{id}/lift-candidates/{cid}", h.RejectLiftCandidate)
			r.Post("/activities/{id}/lifts/confirm-all", h.ConfirmAllLiftCandidates)
			r.Post("/activities/{id}/lifts/reject-all", h.RejectAllLiftCandidates)
			r.Post("/activities/{id}/lifts/acknowledge", h.AcknowledgeLifts)
			r.Post("/activities/{id}/lifts/recalculate-all", h.RecalculateActivityLifts)
			r.Get("/activities/{id}/lifts/detection-config", h.GetLiftDetectionConfig)
			r.Put("/activities/{id}/lifts/detection-config", h.PutLiftDetectionConfig)
			r.Delete("/activities/{id}/lifts/detection-config", h.DeleteLiftDetectionConfig)
			r.Post("/lift-candidates/{id}/restore", h.RestoreLiftCandidate)
			r.Post("/lifts/recalculate-all", h.RecalculateLifts)

			// Track Editor
			r.Get("/activities/{id}/edits", h.GetActivityEdits)
			r.Put("/activities/{id}/edits", h.PutActivityEdits)
			r.Delete("/activities/{id}/edits", h.DeleteActivityEdits)
			r.Post("/activities/{id}/edits/detect-hr-spikes", h.DetectHRSpikesHandler)
			r.Post("/activities/{id}/edits/detect-gps-outliers", h.DetectGPSOutliersHandler)
			r.Post("/activities/{id}/edits/apply", h.ApplyActivityEdits)

			// Non-destructive edit operations (Trim / Split / Merge)
			r.Post("/activities/{id}/trim", h.TrimActivity)
			r.Post("/activities/{id}/split", h.SplitActivity)
			r.Post("/fusion-merge", h.FusionMerge) // unified timeline, no target
			r.Post("/activities/{id}/revert-fusion", h.RevertFusion)

			// Media Upload (multi-file, EXIF auto-assignment)
			r.Post("/upload/media", h.UploadMedia)

			// Import Queue
			r.Get("/import-queue", h.ListImportQueue)
			r.Get("/import-queue/count", h.CountImportQueue)
			r.Post("/import-queue/resolve-settled", h.ResolveSettledSportConflicts)
			r.Get("/import-queue/ignored-photos", h.CountIgnoredImportPhotos)
			r.Delete("/import-queue/ignored-photos", h.ClearIgnoredImportPhotos)
			r.Patch("/import-queue/{id}", h.PatchImportQueueItem)
			r.Delete("/import-queue/{id}", h.DeleteImportQueueItem)
			r.Post("/import-queue/{id}/assign", h.AssignImportQueueItem)
			r.Post("/import-queue/{id}/resolve-pdf", h.ResolvePDFQueueItem)
			r.Get("/import-queue/{id}/thumb", h.GetImportQueueItemThumb)
			r.Get("/import-queue/{id}/preview", h.GetImportQueueItemPreview)

			// Tag Zones
			r.Get("/tag-zones/{tagId}", h.GetTagZone)
			r.Put("/tag-zones/{tagId}", h.UpsertTagZone)
			r.Delete("/tag-zones/{tagId}", h.DeleteTagZone)

			// ML User Settings (per-user preferences)
			r.Get("/settings/ml/chat-profile-defaults", h.GetChatProfileDefaults)
			r.Get("/settings/ml/user", h.GetMLUserSettings)
			r.Put("/settings/ml/user/{key}", h.PutMLUserSetting)

			// LLM User Settings
			r.Get("/user/llm-config", h.GetLLMUserConfig)
			r.Get("/user/llm-config/options", h.GetLLMUserOptions)
			r.Patch("/user/llm-config", h.PatchLLMUserConfig)

			// Readiness preferences (per-user manual source override)
			r.Get("/user/readiness-preferences", h.GetUserReadinessPreferences)
			r.Put("/user/readiness-preferences", h.PutUserReadinessPreferences)

			// Health data
			r.Route("/health", func(r chi.Router) {
				r.Get("/daily-summary", h.GetHealthDailySummaries)
				r.Get("/sleep", h.GetHealthSleep)
				r.Get("/hrv", h.GetHealthHRV)
				r.Get("/weight", h.GetHealthWeight)
				r.Post("/weight", h.CreateHealthWeightEntry)
				r.Get("/readiness", h.GetHealthReadiness)
				r.Get("/training-load", h.GetHealthTrainingLoad)
				r.Get("/stress", h.GetHealthStress)
				r.Get("/spo2", h.GetHealthSpO2)
				r.Get("/blood-pressure", h.GetHealthBloodPressure)
				r.Post("/blood-pressure", h.CreateHealthBloodPressure)
				r.Post("/resting-heart-rate", h.CreateHealthRestingHeartRate)
				r.Get("/fitness-age", h.GetHealthFitnessAge)
				r.Get("/overview", h.GetHealthOverview)
				r.Get("/monitoring", h.GetHealthMonitoring)
				r.Get("/monitoring/daily", h.GetHealthMonitoringDaily)
			})

			// Import from external URL (skadia:// deep-link handler)
			r.Post("/import/from-url", h.ImportFromURL)

			// Garmin Import
			r.Post("/import/garmin/detect", h.DetectGarminModules)
			r.Post("/import/garmin/scan", h.ScanGarminExport)
			r.Post("/import/garmin/start", h.StartGarminImport)
			r.Post("/import/garmin/upload-zip", h.UploadGarminZIP)
			r.Post("/import/garmin/upload-zip-scan", h.UploadGarminZIPScan)
			r.Get("/import/garmin/jobs/{id}", h.GetGarminImportJob)

			// Strava Import
			r.Post("/import/strava/detect", h.DetectStravaModules)
			r.Post("/import/strava/scan", h.ScanStravaExport)
			r.Post("/import/strava/start", h.StartStravaImport)
			r.Post("/import/strava/upload-zip", h.UploadStravaZIP)
			r.Post("/import/strava/upload-zip-scan", h.UploadStravaZIPScan)
			r.Get("/import/strava/jobs/{id}", h.GetStravaImportJob)

			// Komoot Import
			r.Post("/import/komoot/login", h.KomootLogin)
			r.Post("/import/komoot/scan", h.KomootScan)
			r.Post("/import/komoot/start", h.KomootStartImport)
			r.Get("/import/komoot/jobs/{id}", h.GetKomootImportJob)
			r.Get("/import/komoot/credentials", h.KomootCredentialsStatus)
			r.Delete("/import/komoot/credentials", h.KomootDeleteCredentials)

			// Fusion Queue (Tier-2 GPS-Similarity)
			r.Get("/fusion-queue", h.GetFusionQueue)
			r.Post("/fusion-queue/rescan", h.RescanFusionQueue)
			r.Post("/fusion-candidates/dismiss", h.DismissFusionCandidate)

			// Recording Groups
			r.Get("/recording-groups", h.GetRecordingGroups)
			r.Post("/recording-groups", h.CreateRecordingGroup)
			r.Get("/recording-groups/{id}", h.GetRecordingGroup)
			r.Get("/recording-groups/{id}/members", h.GetRecordingGroupMembers)
			r.Post("/recording-groups/{id}/members", h.AddGroupMember)
			r.Post("/recording-groups/{id}/dissolve", h.DissolveRecordingGroup)
			r.Patch("/recording-groups/{id}/primary", h.SetRecordingGroupPrimary)
			r.Patch("/recording-groups/{id}/sport-type", h.SetRecordingGroupSportType)

			// Chat
			r.Mount("/chat", h.ChatRoutes())

			// Analytics
			r.Mount("/analytics", analyticsHandler.Routes())

			// ML Status
			r.Get("/ml/status", analyticsHandler.GetMLStatus)

			// Running Form
			r.Get("/running-form/baseline", h.GetRunningFormBaseline)
			r.Get("/running-form/trend", h.GetRunningFormTrend)

			// Mobile: Device Registration (FCM/APNs)
			r.Post("/devices/register", h.RegisterDevice)
			r.Get("/devices", h.ListDevices)
			r.Delete("/devices/{id}", h.DeleteDevice)

			// Hardware (Devices & Sensors)
			r.Get("/hardware", h.ListHardware)
			r.Post("/hardware/merge", h.MergeHardware)
			r.Get("/hardware/{id}", h.GetHardware)
			r.Patch("/hardware/{id}", h.PatchHardware)
			r.Delete("/hardware/{id}", h.DeleteHardware)
			r.Get("/hardware/{id}/activities", h.ListHardwareActivities)
			r.Get("/hardware/{id}/value-rules", h.ListDeviceValueRules)
			r.With(middleware.RateLimitPerUserProblem(authRL, "value-rules-apply:", 10.0/60, 5)).
				Post("/hardware/{id}/value-rules/apply", h.ApplyDeviceValueRules)
			r.Put("/hardware/{id}/value-rules/{metric}", h.PutDeviceValueRule)
			r.Delete("/hardware/{id}/value-rules/{metric}", h.DeleteDeviceValueRule)

			// Mobile: Health Data Ingest
			r.Post("/import/health-data", h.IngestHealthData)

			// Notifications
			r.Get("/notifications", h.ListNotifications)
			r.Get("/notifications/unread-count", h.GetUnreadCount)
			r.Post("/notifications/read-all", h.MarkAllNotificationsRead)
			r.Post("/notifications/{id}/read", h.MarkNotificationRead)
			r.Delete("/notifications", h.DeleteAllNotifications)
			r.Delete("/notifications/{id}", h.DeleteNotification)

			// Routing (BRouter proxy + auto-route suggestion)
			r.Post("/routing/route", h.RouteViabrouter)
			r.Post("/routes/suggest", h.SuggestRoutes)
			r.Get("/routing/status", h.RoutingGraphStatus)
			r.Post("/routing/route-internal", h.RouteCalculate)
			r.Route("/routing/profiles", func(r chi.Router) {
				r.Get("/", h.HandleListProfiles)
				r.Post("/", h.HandleCreateProfile)
				r.Post("/import", h.HandleImportProfiles)
				r.Get("/defaults/{name}", h.HandleGetProfileDefaults)
				r.Put("/{id}", h.HandleUpdateProfile)
				r.Delete("/{id}", h.HandleDeleteProfile)
				r.Get("/{id}/export", h.HandleExportProfile)
			})

			// Planned Routes (CRUD)
			r.Get("/routes", h.ListRoutes)
			r.Post("/routes", h.CreateRoute)
			r.Post("/routes/sport-assignments", h.AssignRouteSports)
			r.Get("/routes/{id}", h.GetRoute)
			r.Patch("/routes/{id}", h.UpdateRoute)
			r.Delete("/routes/{id}", h.DeleteRoute)
			r.Post("/routes/{id}/duplicate", h.DuplicateRoute)
			r.Post("/routes/{id}/snapshots", h.CreateRouteSnapshot)
			r.Post("/routes/{id}/publication-privacy-review", h.CreateRoutePublicationPrivacyReview)
			r.Post("/routes/{id}/publish-course", h.PublishRouteCourse)
			r.Post("/routes/{id}/fork", h.ForkRoute)
			r.Post("/routes/{id}/relationships", h.CreateRouteRelationship)
			r.Post("/route-publications/{id}/relationships", h.CreateRouteCourseRelationship)
			r.Get("/routes/{id}/gpx", h.ExportRouteGPX)
			r.Put("/routes/{id}/tags", h.SetRouteTags)
			r.Post("/routes/{id}/tags/{tagId}", h.AddRouteTag)
			r.Delete("/routes/{id}/tags/{tagId}", h.RemoveRouteTag)
			r.Post("/routes/{id}/photos", h.UploadRoutePhoto)
			r.Delete("/routes/{id}/photos/{photoId}", h.DeleteRoutePhoto)
			r.Put("/routes/{id}/photos/reorder", h.ReorderRoutePhotos)
			r.Get("/routes/{id}/photos/{photoId}/thumb", h.StreamRoutePhotoThumb)
			r.Get("/routes/{id}/photos/{photoId}/preview", h.StreamRoutePhotoPreview)
			r.Get("/routes/{id}/photos/{photoId}/full", h.StreamRoutePhotoFull)
			r.Post("/routes/from-activity/{activityId}", h.RouteFromActivity)
			r.Get("/routes/from-activity/{activityId}/draft", h.RouteDraftFromActivity)
			r.Get("/routes/from-activity/{activityId}/waypoints", h.RouteFromActivityWaypoints)

			// POI search
			r.Get("/search/pois", h.SearchPOIs)
		})
	})

	// Freeze the valid-route index once all routes and mounted sub-routers exist.
	apiScopeEnforcer.Freeze()
}
