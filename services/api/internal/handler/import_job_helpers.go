package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// importJobCallbacks bundles the DB operations that differ between Garmin and Strava.
type importJobCallbacks struct {
	// label is used in log messages, e.g. "garmin" or "strava".
	label string
	// createJob inserts a new import job row and returns the job UUID.
	createJob func(ctx context.Context, userID, sourcePath string) (string, error)
	// failJob marks a job as failed with the given error message.
	failJob func(ctx context.Context, jobID, errMsg string) error
	// completeJob marks a job as completed with the collected non-fatal errors.
	completeJob func(ctx context.Context, jobID string, errs []string) error
	// updateCurrentModule updates the "current_module" field of the job row.
	updateCurrentModule func(ctx context.Context, jobID, module string) error
	// updateModuleProgress updates the completed/total counters of the job row.
	updateModuleProgress func(ctx context.Context, jobID string, completed, total int) error
}

// categoryStats is the per-module result returned by the scan endpoints.
type categoryStats struct {
	Found    int `json:"found"`
	Existing int `json:"existing"`
	New      int `json:"new"`
}

// startImportAsync creates the job row, starts the async goroutine via runFn and writes
// 202 Accepted with the job ID. It is the shared core of StartGarminImport /
// StartStravaImport and UploadGarminZIP / UploadStravaZIP.
func (h *Handler) startImportAsync(
	w http.ResponseWriter, r *http.Request, userID, sourcePath string,
	isTempPath bool, cb importJobCallbacks,
	runFn func(context.Context, string, importutil.DirSource),
) {
	source, ok := h.openImportSource(w, r, userID, sourcePath, isTempPath)
	if !ok {
		return
	}
	finish := func() { defer source.Close(); _ = source.RemoveUpload() }
	jobID, err := cb.createJob(r.Context(), userID, sourcePath)
	if err != nil {
		slog.Error("create "+cb.label+" import job failed", "error", err)
		finish()
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create import job", r.URL.Path)
		return
	}

	go func() {
		defer finish()
		runFn(context.Background(), jobID, source)
	}()

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

// makeProgressCallbacks builds the OnProgress / OnModuleComplete funcs used inside
// ImportParams, wired to the correct DB update methods via cb.
func makeProgressCallbacks(cb importJobCallbacks, logTag, jobID string) (
	onProgress func(current, total int, msg string),
	onModuleComplete func(completed, total int, name string),
) {
	onProgress = func(_, _ int, msg string) {
		if err := cb.updateCurrentModule(context.Background(), jobID, msg); err != nil {
			slog.Warn(logTag+": update current module failed", "error", err)
		}
	}
	onModuleComplete = func(completed, total int, _ string) {
		if err := cb.updateModuleProgress(context.Background(), jobID, completed, total); err != nil {
			slog.Warn(logTag+": update module progress failed", "error", err)
		}
	}
	return
}

// buildScanResult iterates detected modules, fills per-module categoryStats, and calls
// existingFn for any module that has an existence check defined.
//
// existingFn receives the module name and returns (count, error).  Return (0, nil) for
// modules that don't need an existence check.
func buildScanResult(
	ctx context.Context,
	logPrefix string,
	modules []importutil.DetectedModule,
	existingFn func(ctx context.Context, moduleName string) (int, error),
) map[string]categoryStats {
	result := make(map[string]categoryStats, len(modules))
	for _, m := range modules {
		if !m.Available {
			continue
		}
		stats := categoryStats{Found: m.ItemCount}
		existing, err := existingFn(ctx, m.Name)
		if err != nil {
			slog.Warn(logPrefix+": existence check failed", "module", m.Name, "error", err)
		} else {
			stats.Existing = existing
		}
		stats.New = max(stats.Found-stats.Existing, 0)
		result[m.Name] = stats
	}
	return result
}

// resolveImportSourcePath validates sourcePath for userID, enforces the
// capability gate for non-temp paths, and confirms the target directory exists
// before any detect, scan, or job-creation work begins.
func (h *Handler) resolveImportSourcePath(w http.ResponseWriter, r *http.Request, userID, sourcePath string) (cleaned string, isTemp bool, ok bool) {
	cleaned, isTemp, err := importutil.ValidateImportSourcePathForUser(sourcePath, userID, h.importAllowedDirs())
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return "", false, false
	}
	if !h.requireImportPathAvailable(w, r, isTemp) {
		return "", false, false
	}
	if !isTemp {
		if err := importutil.RequireExistingDir(cleaned); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return "", false, false
		}
	}
	return cleaned, isTemp, true
}

func (h *Handler) openImportSource(w http.ResponseWriter, r *http.Request, userID, path string, temp bool) (importutil.DirSource, bool) {
	src, err := importutil.OpenImportSource(path, userID, temp, h.importAllowedDirs())
	if err == nil {
		return src, true
	}
	if errors.Is(err, importutil.ErrImportLockUnavailable) {
		httputil.WriteProblem(w, 503, "Service Unavailable", "file access failed", "import_failed", r.URL.Path)
	} else {
		httputil.WriteProblem(w, 409, "Conflict", "file access failed", "import_upload_unavailable", r.URL.Path)
	}
	return src, false
}
