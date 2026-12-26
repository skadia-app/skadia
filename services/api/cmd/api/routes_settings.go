package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// mountSettingsRoutes registers the profile, settings, privacy zone and
// preference routes of the signed-in user. It expects the authenticated
// /api/v1 router.
func mountSettingsRoutes(r chi.Router, h *handler.Handler) {
	r.Get("/me", h.GetMe)
	r.Patch("/me", h.UpdateMe)

	r.Get("/settings/limits", h.GetSettingsLimits)

	r.With(middleware.RequireSessionJWT()).Get("/settings/map-viewport", h.GetMapViewport)
	r.With(middleware.RequireSessionJWT()).Put("/settings/map-viewport", h.PutMapViewport)

	r.With(middleware.RequireSessionJWT()).Get("/settings/sport-colors", h.GetSportColors)
	r.With(middleware.RequireSessionJWT()).Patch("/settings/sport-colors", h.PatchSportColors)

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

	r.Get("/privacy-zones", h.ListPrivacyZones)
	r.Post("/privacy-zones", h.CreatePrivacyZone)
	r.Put("/privacy-zones/{id}", h.UpdatePrivacyZone)
	r.Delete("/privacy-zones/{id}", h.DeletePrivacyZone)

	r.Get("/settings/hotfolder", h.GetHotfolderSettings)
	r.Put("/settings/hotfolder", h.UpdateHotfolderSettings)

	// Compat shims: read/write user_file_schemas (legacy column dropped).
	// Kept registered for existing API clients; the deprecation notice
	// on the handlers points new callers at the replacement routes.
	r.Get("/settings/shadow-fs", h.GetShadowFSSettingsCompat)
	r.Put("/settings/shadow-fs", h.UpdateShadowFSSettingsCompat)
	r.Post("/shadow-fs/preview-rename", h.PreviewRename)
	r.Post("/shadow-fs/execute-rename", h.ExecuteRename)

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
}
