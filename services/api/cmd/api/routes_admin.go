package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountAdminRoutes registers the admin-only routes under /admin. It expects
// the authenticated /api/v1 router.
func mountAdminRoutes(
	r chi.Router,
	authHandler *auth.Handler,
	h *handler.Handler,
	tasksAdmin *handler.TasksAdminHandler,
	geodataH *handler.GeodataHandler,
) {
	r.Route("/admin", func(r chi.Router) {
		r.Use(middleware.RequireAdmin())
		manage := r.With(middleware.DatabaseAdministration)
		r = r.With(middleware.DatabaseIdentity)

		// Backfill / batch operations
		r.Post("/backfill-heatmap", h.BackfillHeatmap)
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

		// Geodata areas: catalogue, areas, plan, storage, defaults. The areas,
		// the requests of all users and the settings belong to the instance.
		geodataH.Routes(manage)

		// DEM
		r.Get("/dem-status", h.GetDEMStatus)
		r.Get("/dem/status", h.GetDEMRegionStatus)
		r.Post("/dem/import", h.ImportDEM)

		// Background jobs: catalogue, schedules, runs, workers, settings.
		// They are the work of the instance: the account of the calling
		// admin sees none of the system schedules, of the workers or of the
		// runs of other accounts.
		tasksAdmin.Routes(manage)

		// Routing infrastructure
		r.Get("/routing/vf-encoding-coverage", h.GetVfEncodingCoverage)
		r.Put("/routing/cache-budget", h.SetCacheBudget)
		r.Post("/routing/brouter-profiles", h.HandleUploadBrouterProfile)
		r.Delete("/routing/brouter-profiles/{name}", h.HandleDeleteBrouterProfile)

		// LLM config (system-level): the model settings and the trust limit
		// of the instance, which no account may write.
		manage.Get("/llm-config", h.GetLLMConfig)
		manage.Put("/llm-config/{role}", h.PutLLMConfigRole)
		manage.Patch("/llm-config/{role}/eval-waiver", h.PatchLLMConfigEvalWaiver)
		manage.Post("/llm-config/{role}/eval", h.PostLLMConfigEval)
		manage.Delete("/llm-config/{role}/model-evals", h.DeleteLLMModelEval)
		manage.Get("/llm-config/models", h.GetLLMModels)
		manage.Get("/llm-config/max-auto-confirm-level", h.GetAdminChatWriteTrustLimit)
		manage.Put("/llm-config/max-auto-confirm-level", h.PutAdminChatWriteTrustLimit)
		manage.Post("/llm-config/models", h.PostLLMModels)
		manage.Post("/llm-config/test", h.TestLLMConnection)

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
		r.Get("/encryption", h.GetAdminEncryption)
		r.Get("/speech", h.GetAdminSpeech)

		// ShadowFS dashboard & reconciliation
		// The overview counts the files of all accounts.
		manage.Get("/storage", h.StorageDashboard)
		r.Post("/storage/reconcile", h.StartReconciliation)
		r.Post("/storage/backfill-thumbnails", h.BackfillThumbnails)
		r.Post("/storage/backfill-meta", h.BackfillMetaSidecars)

		// Photo batch operations
		r.Post("/photos/recompute-previews", h.RecomputePhotoPreviews)
		r.Post("/photos/recompute-thumbnails", h.RecomputePhotoThumbnails)
		r.Post("/photos/recompute-embeddings", h.RecomputePhotoEmbeddings)

		// User management
		manage.Get("/users", authHandler.AdminListUsers)
		manage.Post("/users", authHandler.AdminCreateUser)
		manage.Post("/users/{id}/activate", authHandler.AdminActivateUser)
		manage.Post("/users/{id}/deactivate", authHandler.AdminDeactivateUser)
		manage.Post("/users/{id}/reset-password", authHandler.AdminResetPassword)
		manage.Get("/users/{id}/sessions", authHandler.AdminListUserSessions)
		manage.Post("/users/{id}/revoke-sessions", authHandler.AdminRevokeUserSessions)
		manage.Get("/users/{id}/api-keys", authHandler.AdminListUserAPIKeys)
		manage.Delete("/users/{id}/api-keys/{keyId}", authHandler.AdminRevokeUserAPIKey)
		manage.Post("/users/{id}/revoke-api-keys", authHandler.AdminRevokeAllUserAPIKeys)
		manage.Post("/users/{id}/hotfolder", h.AdminToggleUserHotfolder)
		manage.Post("/users/{id}/set-admin", authHandler.AdminSetUserAdmin)
		manage.Delete("/users/{id}", authHandler.AdminDeleteUser)
		manage.Get("/audit-log", authHandler.AdminAuditLog)
		manage.Post("/users/{id}/restore", authHandler.AdminRestoreUser)

		// Server settings
		manage.Get("/settings", h.AdminGetSettings)
		manage.Put("/settings", h.AdminPutSettings)
		manage.Post("/settings/reload", h.AdminReloadSettings)
		manage.Post("/settings/test-email", h.AdminTestEmail)
		manage.Get("/email/templates", h.AdminListEmailTemplates)
		manage.Get("/email/templates/{key}", h.AdminGetEmailTemplate)
		manage.Put("/email/templates/{key}", h.AdminPutEmailTemplate)
		manage.Post("/email/templates/{key}/preview", h.AdminPreviewEmailTemplate)
		manage.Post("/email/templates/{key}/test", h.AdminTestEmailTemplate)
		manage.Delete("/email/templates/{key}", h.AdminResetEmailTemplate)

		// Library admin settings
		manage.Get("/library-settings", h.GetAdminLibrarySettings)
		manage.Put("/library-settings", h.UpdateAdminLibrarySettings)
		manage.Get("/users/{id}/library-dir", h.GetAdminUserLibraryDir)
		manage.Put("/users/{id}/library-dir", h.UpdateAdminUserLibraryDir)
		r.Post("/users/{id}/files/{type}/rename-execute", h.PostAdminRenameUser)
		r.Post("/rename-execute-bulk", h.PostAdminRenameBulk)

		// Map layers — admin CRUD + system layer visibility.
		// Admin GET includes disabled rows; GET /api/v1/map-layers filters them out.
		r.Get("/map-layers", h.GetAdminMapLayers)
		manage.Post("/map-layers", h.CreateMapLayer)
		manage.Patch("/map-layers/{id}", h.PatchMapLayer)
		manage.Delete("/map-layers/{id}", h.DeleteMapLayer)
		manage.Post("/map-layers/sort", h.BulkSortMapLayers)
		manage.Patch("/weather-sources/{key}", h.SetWeatherSource)
		manage.Patch("/system-layer-visibility/{key}", h.PatchSystemLayerVisibility)
	})
}
