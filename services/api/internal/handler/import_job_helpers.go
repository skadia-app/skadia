package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// importJobCallbacks bundles the DB operations that differ between Garmin and Strava.
type importJobCallbacks struct {
	// label is used in log messages, e.g. "garmin" or "strava".
	label string
	kind  string
	// createJob inserts a new import job row and returns the job UUID.
	createJob func(ctx context.Context, userID, sourcePath string) (string, error)
	// failJob marks a job as failed with all diagnostics up to the fatal error.
	failJob func(ctx context.Context, jobID string, errs []string) error
	// completeJob ends a job with its counts and the collected errors.
	completeJob func(ctx context.Context, jobID string, outcome database.ImportJobOutcome) error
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
	// Kinds splits the found items if the module imports several kinds.
	Kinds []importutil.KindCount `json:"kinds,omitempty"`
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
	ctx, ok := h.detachedJob(r.Context(), "", cb.kind, userID)
	if !ok {
		finish()
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create import job", r.URL.Path)
		return
	}
	jobID, err := cb.createJob(r.Context(), userID, sourcePath)
	if err != nil {
		slog.Error("create "+cb.label+" import job failed", "reason", importdiag.LogReason(err))
		finish()
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create import job", r.URL.Path)
		return
	}

	dbaccount.Go(ctx, func(ctx context.Context) {
		defer finish()
		runFn(ctx, jobID, source)
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

// makeProgressCallbacks builds the OnProgress / OnModuleComplete funcs used inside
// ImportParams, wired to the correct DB update methods via cb.
func makeProgressCallbacks(ctx context.Context, cb importJobCallbacks, logTag, jobID string) (
	onProgress func(current, total int, msg string),
	onModuleComplete func(completed, total int, name string),
) {
	jobs := dbaccount.System(ctx, dbaccount.Jobs)
	onProgress = func(current, total int, msg string) {
		progressMsg := importdiag.Progress(current, total, msg)
		if err := cb.updateCurrentModule(jobs, jobID, progressMsg); err != nil {
			slog.Warn(logTag+": update current module failed", "job_id", jobID, "reason", importdiag.LogReason(err))
		}
	}
	onModuleComplete = func(completed, total int, _ string) {
		if err := cb.updateModuleProgress(jobs, jobID, completed, total); err != nil {
			slog.Warn(logTag+": update module progress failed", "job_id", jobID, "reason", importdiag.LogReason(err))
		}
	}
	return
}

// finish stores the outcome of a run and reports whether the run came to its
// end. It keeps the fatal classification separate from the safe messages: the
// report ends with the terminal failure, after any earlier errors. A run with
// errors that achieved nothing is a failed job as well.
func (cb importJobCallbacks) finish(ctx context.Context, jobID string, report importutil.RunReport, runErr error) bool {
	ctx = dbaccount.System(context.WithoutCancel(ctx), dbaccount.Jobs)
	var err error
	if runErr != nil {
		errs := report.Errors
		if len(errs) == 0 {
			errs = []string{importdiag.SafeErrorReason(runErr)}
		}
		slog.Error(cb.label+" import failed", "job_id", jobID, "reason", importdiag.JobError(errs[len(errs)-1]))
		err = cb.failJob(ctx, jobID, errs)
	} else {
		outcome := database.ImportJobOutcome{Failed: report.Failed(), Results: report.Kinds, Errors: report.Errors}
		slog.Info(cb.label+" import finished", "job_id", jobID, "failed", outcome.Failed, "errors", len(report.Errors))
		err = cb.completeJob(ctx, jobID, outcome)
	}
	if err != nil {
		slog.Warn(cb.label+" import: failed to record job result", "job_id", jobID, "reason", importdiag.LogReason(err))
		return false
	}
	return runErr == nil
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
		stats := categoryStats{Found: m.ItemCount, Kinds: m.Kinds}
		existing, err := existingFn(ctx, m.Name)
		if err != nil {
			slog.Warn(logPrefix+": existence check failed", "module", importdiag.Module(m.Name), "reason", importdiag.LogReason(err))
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
		code, detail := "import_invalid_path", "invalid path"
		if errors.Is(err, importutil.ErrUploadDirUnavailable) {
			code, detail = "import_upload_unavailable", importutil.ErrUploadDirUnavailable.Error()
		}
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", detail, code, r.URL.Path)
		return "", false, false
	}
	if !h.requireImportPathAvailable(w, r, isTemp) {
		return "", false, false
	}
	if !isTemp {
		if err := importutil.RequireExistingDir(cleaned, h.importAllowedDirs()); err != nil {
			httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", importutil.ErrImportSourceUnavailable.Error(), "import_source_unavailable", r.URL.Path)
			return "", false, false
		}
	}
	return cleaned, isTemp, true
}

// writeImportStorageUnavailable reports a server-side storage failure without
// exposing filesystem paths or untrusted error text in the response or log.
func writeImportStorageUnavailable(w http.ResponseWriter, path string, err error) {
	reason := "unavailable"
	switch {
	case errors.Is(err, syscall.ENOSPC):
		reason = "no space"
	case errors.Is(err, syscall.EDQUOT):
		reason = "disk quota"
	case errors.Is(err, importutil.ErrImportLockUnavailable):
		reason = "lock unavailable"
	}
	slog.Error("import storage unavailable", "reason", reason)
	httputil.WriteProblem(w, http.StatusServiceUnavailable, "Service Unavailable", "file access failed", "import_failed", path)
}

func (h *Handler) openImportSource(w http.ResponseWriter, r *http.Request, userID, path string, temp bool) (importutil.DirSource, bool) {
	src, err := importutil.OpenImportSource(path, userID, temp, h.importAllowedDirs())
	if err == nil {
		return src, true
	}
	writeImportSourceProblem(w, r.URL.Path, err)
	return src, false
}

// decodeImportRequest reads the user and the JSON body of an account import
// request into req. When ok is false, the request has been answered.
func decodeImportRequest(w http.ResponseWriter, r *http.Request, req any) (userID string, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", false
	}
	if err := json.NewDecoder(r.Body).Decode(req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return "", false
	}
	return userID, true
}

// openRequestedImportSource handles the common start of the detect and scan
// requests of account imports: it reads the user, decodes the
// {"source_path": "..."} body, resolves the path for that user and opens it.
// When ok is false, the request has been answered. The caller closes the
// source.
func (h *Handler) openRequestedImportSource(w http.ResponseWriter, r *http.Request) (userID string, source importutil.DirSource, ok bool) {
	var req struct {
		SourcePath string `json:"source_path"`
	}
	userID, ok = decodeImportRequest(w, r, &req)
	if !ok {
		return "", source, false
	}
	cleaned, isTemp, ok := h.resolveImportSourcePath(w, r, userID, req.SourcePath)
	if !ok {
		return "", source, false
	}

	source, ok = h.openImportSource(w, r, userID, cleaned, isTemp)
	return userID, source, ok
}

// openUploadedImportSource stores the ZIP of an upload request in a directory
// bound to the user and opens it. When ok is false, the request has been
// answered. The caller closes the source.
func (h *Handler) openUploadedImportSource(w http.ResponseWriter, r *http.Request) (userID, tmpDir string, source importutil.DirSource, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", "", source, false
	}
	tmpDir, ok = parseUploadedZIP(w, r, userID, r.URL.Path)
	if !ok {
		return "", "", source, false
	}
	source, ok = h.openImportSource(w, r, userID, tmpDir, true)
	return userID, tmpDir, source, ok
}

// importStart is a checked request to start an account import.
type importStart struct {
	userID     string
	sourcePath string
	isTemp     bool
	modules    []string
	options    importer.ImportOptions
}

// readImportStart reads a request to start an account import and resolves its
// source path for the user. When ok is false, the request has been answered.
func (h *Handler) readImportStart(w http.ResponseWriter, r *http.Request) (start importStart, ok bool) {
	var req struct {
		SourcePath string               `json:"source_path"`
		Modules    []string             `json:"modules"`
		Options    importOptionsRequest `json:"options"`
	}
	userID, ok := decodeImportRequest(w, r, &req)
	if !ok {
		return start, false
	}
	cleaned, isTemp, ok := h.resolveImportSourcePath(w, r, userID, req.SourcePath)
	if !ok {
		return start, false
	}
	// Older wizards can still submit hidden dates after deselecting activities.
	if len(req.Modules) > 0 && !slices.Contains(req.Modules, "activities") {
		req.Options.From, req.Options.Through = nil, nil
	}
	options, ok := h.resolveImportOptions(w, r, userID, req.Options)
	if !ok {
		return start, false
	}
	return importStart{userID: userID, sourcePath: cleaned, isTemp: isTemp, modules: req.Modules, options: options}, true
}

// newImportParams returns the parameters of an account import run that reports
// its progress to the job.
func newImportParams[S any](ctx context.Context, h *Handler, cb importJobCallbacks, logTag, userID, jobID string, src S) importutil.ImportParams[S] {
	onProgress, onModuleComplete := makeProgressCallbacks(ctx, cb, logTag, jobID)
	return importutil.ImportParams[S]{
		Source:           src,
		UserID:           userID,
		DB:               h.DB,
		ShadowFS:         h.ShadowFS,
		ImportService:    h.ImportService,
		JobID:            jobID,
		OnProgress:       onProgress,
		OnModuleComplete: onModuleComplete,
	}
}

// availableModules returns the names of the modules an export has items for.
func availableModules(modules []importutil.DetectedModule) []string {
	names := make([]string, 0, len(modules))
	for _, m := range modules {
		if m.Available {
			names = append(names, m.Name)
		}
	}
	return names
}

func writeImportSourceProblem(w http.ResponseWriter, path string, err error) {
	if errors.Is(err, importutil.ErrImportLockUnavailable) {
		writeImportStorageUnavailable(w, path, err)
		return
	}
	code := "import_upload_unavailable"
	if errors.Is(err, importutil.ErrUploadDirBusy) {
		code = "import_upload_busy"
	}
	httputil.WriteProblem(w, http.StatusConflict, "Conflict", "file access failed", code, path)
}
