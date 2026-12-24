package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountImportRoutes registers the import from a URL, the imports of provider
// exports and the import queue. It expects the authenticated /api/v1 router.
func mountImportRoutes(r chi.Router, h *handler.Handler) {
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

	r.Get("/imports", h.GetImports)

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
}
