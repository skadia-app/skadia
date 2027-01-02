package handler

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// buildGarminRegistry returns a registry with all available importers.
func (h *Handler) buildGarminRegistry() *garmin.ImportRegistry {
	r := garmin.NewRegistry()
	r.Register(&garmin.ProfileImporter{})
	r.Register(&garmin.GearImporter{})
	r.Register(&garmin.ActivitiesImporter{})
	r.Register(&garmin.StepsImporter{})
	r.Register(&garmin.MonitoringFITImporter{})
	r.Register(&garmin.CoursesImporter{})
	return r
}

// garminJobCallbacks returns the importJobCallbacks wired to the Garmin DB methods.
func (h *Handler) garminJobCallbacks() importJobCallbacks {
	return importJobCallbacks{
		label:                "garmin",
		kind:                 "garmin_import",
		createJob:            h.DB.CreateGarminImportJob,
		failJob:              h.DB.FailGarminImportJob,
		completeJob:          h.DB.CompleteGarminImportJob,
		updateCurrentModule:  h.DB.UpdateGarminImportCurrentModule,
		updateModuleProgress: h.DB.UpdateGarminImportModuleProgress,
	}
}

// DetectGarminModules probes a Garmin export directory and returns available import modules.
//
// POST /api/v1/import/garmin/detect
// Body: {"source_path": "/path/to/garmin/export"}
func (h *Handler) DetectGarminModules(w http.ResponseWriter, r *http.Request) {
	_, source, ok := h.openRequestedImportSource(w, r)
	if !ok {
		return
	}
	defer source.Close()
	src := &garmin.DirSource{DirSource: source}
	registry := h.buildGarminRegistry()
	modules := registry.Detect(src)

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"modules": modules})
}

// StartGarminImport starts an async Garmin export import job.
//
// POST /api/v1/import/garmin/start
// Body: {"source_path": "/path/to/garmin/export", "modules": ["activities", "profile"]}
func (h *Handler) StartGarminImport(w http.ResponseWriter, r *http.Request) {
	start, ok := h.readImportStart(w, r)
	if !ok {
		return
	}

	cb := h.garminJobCallbacks()
	h.startImportAsync(w, r, start.userID, start.sourcePath, start.isTemp, cb,
		func(ctx context.Context, jobID string, source importutil.DirSource) {
			src := &garmin.DirSource{DirSource: source}
			params := newImportParams[garmin.ExportSource](ctx, h, cb, "garmin import", start.userID, jobID, src)
			params.Options = start.options
			h.runGarminImport(ctx, cb, "garmin import", start.modules, params)
		},
	)
}

// UploadGarminZIP accepts a multipart ZIP upload of a Garmin GDPR export, extracts it to
// a temporary directory and immediately starts an async import job for all modules.
//
// POST /api/v1/import/garmin/upload-zip
// Body: multipart/form-data { file: <export.zip> }
func (h *Handler) UploadGarminZIP(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	tmpDir, ok := parseUploadedZIP(w, r, userID, r.URL.Path)
	if !ok {
		return
	}

	cb := h.garminJobCallbacks()
	h.startImportAsync(w, r, userID, tmpDir, true, cb,
		func(ctx context.Context, jobID string, source importutil.DirSource) {
			src := &garmin.DirSource{DirSource: source}
			params := newImportParams[garmin.ExportSource](ctx, h, cb, "garmin import (zip)", userID, jobID, src)
			h.runGarminImport(ctx, cb, "garmin import (zip)", nil, params)
		},
	)
}

// runGarminImport runs the modules, starts the matching of imported segments and
// stores the outcome of the job. A completed run invalidates the analytics.
func (h *Handler) runGarminImport(ctx context.Context, cb importJobCallbacks, logTag string, modules []string, params garmin.ImportParams) {
	var report importutil.RunReport
	err := h.DB.CollectLoadChanges(ctx, params.UserID, func(ctx context.Context) (err error) {
		report, err = h.buildGarminRegistry().RunModules(ctx, modules, params)
		return err
	})
	h.startSegmentRecalculationRuns("garmin-import")
	if !cb.finish(ctx, params.JobID, report, err) {
		return
	}
	if h.AnalyticsInvalidator != nil {
		if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(params.UserID); err != nil {
			slog.Warn(logTag+": analytics invalidate failed", "user_id", params.UserID, "reason", importutil.LogReason(err))
		}
	}
}

// GetGarminImportJob returns the current status of an import job.
//
// GET /api/v1/import/garmin/jobs/{id}
func (h *Handler) GetGarminImportJob(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	job, err := h.DB.GetGarminImportJob(r.Context(), userID, jobID)
	if httputil.HandleImportDBErr(w, r, err, "import job not found") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, job)
}

// ScanGarminExport analyses a Garmin export directory without writing to the DB.
// For each import module it returns how many items were found, how many already
// exist in the database, and how many would be new imports.
//
// POST /api/v1/import/garmin/scan
// Body: {"source_path": "/path/to/garmin/export"}
func (h *Handler) ScanGarminExport(w http.ResponseWriter, r *http.Request) {
	userID, source, ok := h.openRequestedImportSource(w, r)
	if !ok {
		return
	}
	defer source.Close()
	result := h.scanGarminSource(r.Context(), "garmin scan", userID, source)

	httputil.WriteJSON(w, http.StatusOK, result)
}

// scanGarminSource counts the items of an opened export per module.
func (h *Handler) scanGarminSource(ctx context.Context, logPrefix, userID string, source importutil.DirSource) map[string]categoryStats {
	src := &garmin.DirSource{DirSource: source}
	modules := h.buildGarminRegistry().Detect(src)
	return buildScanResult(ctx, logPrefix, modules, func(ctx context.Context, name string) (int, error) {
		if name == "activities" {
			return scanExistingGarminActivities(ctx, h, userID, src)
		}
		return 0, nil
	})
}

// scanExistingGarminActivities counts actual eligible archive files already
// represented by the account's recordings, not summary IDs without files.
func scanExistingGarminActivities(ctx context.Context, h *Handler, userID string, src *garmin.DirSource) (int, error) {
	return garmin.CountExistingActivityFiles(ctx, h.DB, userID, src)
}

// UploadGarminZIPScan accepts a ZIP upload, extracts it to a temp directory, runs a scan
// (without starting the import) and returns the scan result + the temp dir path so the
// frontend can show the config wizard before the actual import begins.
//
// POST /api/v1/import/garmin/upload-zip-scan
// Body: multipart/form-data { file: <export.zip> }
func (h *Handler) UploadGarminZIPScan(w http.ResponseWriter, r *http.Request) {
	userID, tmpDir, source, ok := h.openUploadedImportSource(w, r)
	if !ok {
		return
	}
	defer source.Close()
	scanResult := h.scanGarminSource(r.Context(), "garmin zip scan", userID, source)

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"source_path": tmpDir,
		"scan_result": scanResult,
	})
}
