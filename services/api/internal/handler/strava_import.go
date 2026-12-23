package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

// buildStravaRegistry returns a registry with all available Strava importers.
func (h *Handler) buildStravaRegistry() *strava.ImportRegistry {
	r := strava.NewRegistry()
	r.Register(&strava.ProfileImporter{})
	r.Register(&strava.GearImporter{})
	r.Register(&strava.ActivitiesImporter{})
	r.Register(&strava.PrivacyZonesImporter{})
	r.Register(&strava.MediaImporter{})
	r.Register(&strava.RoutesImporter{})
	return r
}

// stravaJobCallbacks returns the importJobCallbacks wired to the Strava DB methods.
func (h *Handler) stravaJobCallbacks() importJobCallbacks {
	return importJobCallbacks{
		label:     "strava",
		createJob: h.DB.CreateStravaImportJob,
		failJob:   h.DB.FailStravaImportJob,
		completeJob: func(ctx context.Context, jobID string, errs []string) error {
			return h.DB.CompleteStravaImportJob(ctx, jobID, database.ImportJobOutcome{Errors: errs})
		},
		updateCurrentModule:  h.DB.UpdateStravaImportCurrentModule,
		updateModuleProgress: h.DB.UpdateStravaImportModuleProgress,
	}
}

// DetectStravaModules probes a Strava export directory and returns available import modules.
//
// POST /api/v1/import/strava/detect
// Body: {"source_path": "/path/to/strava/export"}
func (h *Handler) DetectStravaModules(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		SourcePath string `json:"source_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	cleaned, isTemp, ok := h.resolveImportSourcePath(w, r, userID, req.SourcePath)
	if !ok {
		return
	}
	req.SourcePath = cleaned

	source, ok := h.openImportSource(w, r, userID, req.SourcePath, isTemp)
	if !ok {
		return
	}
	defer source.Close()
	src := &strava.DirSource{DirSource: source}
	registry := h.buildStravaRegistry()
	modules := registry.Detect(src)

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"modules": modules})
}

// StartStravaImport starts an async Strava export import job.
//
// POST /api/v1/import/strava/start
// Body: {"source_path": "/path/to/strava/export", "modules": ["activities", "profile"]}
func (h *Handler) StartStravaImport(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		SourcePath string                  `json:"source_path"`
		Modules    []string                `json:"modules"`
		Options    *importer.ImportOptions `json:"options,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	cleaned, isTemp, ok := h.resolveImportSourcePath(w, r, userID, req.SourcePath)
	if !ok {
		return
	}
	req.SourcePath = cleaned

	cb := h.stravaJobCallbacks()
	h.startImportAsync(w, r, userID, req.SourcePath, isTemp, cb,
		func(ctx context.Context, jobID string, source importutil.DirSource) {
			src := &strava.DirSource{DirSource: source}
			registry := h.buildStravaRegistry()
			onProgress, onModuleComplete := makeProgressCallbacks(cb, "strava import", jobID)

			params := strava.ImportParams{
				Source:           src,
				UserID:           userID,
				DB:               h.DB,
				ShadowFS:         h.ShadowFS,
				ImportService:    h.ImportService,
				JobID:            jobID,
				OnProgress:       onProgress,
				OnModuleComplete: onModuleComplete,
			}
			if req.Options != nil {
				params.Options = *req.Options
			}

			allErrors, err := registry.RunModules(ctx, req.Modules, params)
			if !cb.finish(ctx, jobID, allErrors, err) {
				return
			}
			slog.Info("strava import completed", "job_id", jobID, "errors", len(allErrors))
		},
	)
}

// UploadStravaZIP accepts a multipart ZIP upload of a Strava data export, extracts it to
// a temporary directory and immediately starts an async import job for all modules.
//
// POST /api/v1/import/strava/upload-zip
// Body: multipart/form-data { file: <export.zip> }
func (h *Handler) UploadStravaZIP(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	tmpDir, ok := parseUploadedZIP(w, r, userID, r.URL.Path)
	if !ok {
		return
	}

	cb := h.stravaJobCallbacks()
	h.startImportAsync(w, r, userID, tmpDir, true, cb,
		func(ctx context.Context, jobID string, source importutil.DirSource) {
			src := &strava.DirSource{DirSource: source}
			registry := h.buildStravaRegistry()
			allModules := registry.Detect(src)
			moduleNames := make([]string, 0, len(allModules))
			for _, m := range allModules {
				if m.Available {
					moduleNames = append(moduleNames, m.Name)
				}
			}

			onProgress, onModuleComplete := makeProgressCallbacks(cb, "strava import (zip)", jobID)
			params := strava.ImportParams{
				Source:           src,
				UserID:           userID,
				DB:               h.DB,
				ShadowFS:         h.ShadowFS,
				ImportService:    h.ImportService,
				JobID:            jobID,
				OnProgress:       onProgress,
				OnModuleComplete: onModuleComplete,
			}

			allErrors, err := registry.RunModules(ctx, moduleNames, params)
			if !cb.finish(ctx, jobID, allErrors, err) {
				return
			}
			slog.Info("strava import (zip) completed", "job_id", jobID, "errors", len(allErrors))
		},
	)
}

// GetStravaImportJob returns the current status of an import job.
//
// GET /api/v1/import/strava/jobs/{id}
func (h *Handler) GetStravaImportJob(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	job, err := h.DB.GetStravaImportJob(r.Context(), userID, jobID)
	if httputil.HandleImportDBErr(w, r, err, "import job not found") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, job)
}

// ScanStravaExport analyses a Strava export directory without writing to the DB.
// For each import module it returns how many items were found, how many already
// exist in the database, and how many would be new imports.
//
// POST /api/v1/import/strava/scan
// Body: {"source_path": "/path/to/strava/export"}
func (h *Handler) ScanStravaExport(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		SourcePath string `json:"source_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	cleaned, isTemp, ok := h.resolveImportSourcePath(w, r, userID, req.SourcePath)
	if !ok {
		return
	}
	req.SourcePath = cleaned

	source, ok := h.openImportSource(w, r, userID, req.SourcePath, isTemp)
	if !ok {
		return
	}
	defer source.Close()
	result, ok := h.scanStravaSource(w, r, userID, source)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, result)
}

// scanStravaSource counts the items of an opened export per module. When it
// returns false, it has answered the request or the client is gone.
func (h *Handler) scanStravaSource(w http.ResponseWriter, r *http.Request, userID string, source importutil.DirSource) (map[string]categoryStats, bool) {
	src := &strava.DirSource{DirSource: source}
	registry := h.buildStravaRegistry()

	if _, err := registry.CheckSource(src, nil); err != nil {
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Unprocessable Entity",
			importutil.SafeErrorReason(err), "import_unsupported_language", r.URL.Path)
		return nil, false
	}

	result := buildScanResult(r.Context(), "strava scan", registry.Detect(src), func(ctx context.Context, name string) (int, error) {
		switch name {
		case "activities":
			return scanExistingStravaActivities(ctx, h, userID, src)
		case "media":
			return scanExistingStravaMedia(ctx, h, userID, src)
		}
		return 0, nil
	})
	return result, r.Context().Err() == nil
}

// scanExistingStravaActivities reads activities.csv, collects all Strava activity IDs,
// and returns a count of how many already exist in the DB. Read-only — no writes.
func scanExistingStravaActivities(ctx context.Context, h *Handler, userID string, src *strava.DirSource) (int, error) {
	rows, err := src.ReadCSV("activities.csv")
	if err != nil || len(rows) < 2 {
		return 0, nil
	}

	hdr := stravaCSVHeader(rows[0])
	idColIdx, ok := hdr["Aktivitäts-ID"]
	if !ok {
		return 0, nil
	}

	var stravaIDs []int64
	seen := make(map[int64]struct{})

	for _, row := range rows[1:] {
		if idColIdx >= len(row) {
			continue
		}
		idStr := row[idColIdx]
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		stravaIDs = append(stravaIDs, id)
	}

	if len(stravaIDs) == 0 {
		return 0, nil
	}

	return h.DB.CountExistingStravaActivityIDs(ctx, userID, stravaIDs)
}

// Keep directory scans within the same 500 MiB eligibility limit as ZIP
// extraction and Strava's bounded ReadFile path.
const maxStravaScanMediaBytes int64 = 500 << 20

type stravaMediaScanSource interface {
	ReadCSV(string) ([][]string, error)
	OpenContained(string) (*os.File, error)
}

type stravaMediaCandidate struct {
	path string
	size int64
	row  int
}

// scanExistingStravaMedia counts CSV rows with an exact owned photo match.
// First collect eligible candidate sizes, then hash only sizes present for this
// account. Repeated CSV rows still count individually, as in the module count.
func scanExistingStravaMedia(ctx context.Context, h *Handler, userID string, src stravaMediaScanSource) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	rows, err := src.ReadCSV("media.csv")
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil || len(rows) < 2 {
		return 0, nil
	}
	fileColIdx, ok := stravaCSVHeader(rows[0])["Medien-Dateiname"]
	if !ok {
		return 0, nil
	}
	candidates := make([]stravaMediaCandidate, 0, len(rows)-1)
	sizes := make([]int64, 0)
	seenSizes := make(map[int64]struct{})
	logReadError := func(row int, path string, err error) {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("strava scan: cannot read media file", "row", row, "format", importutil.FileFormatFromName(path), "reason", importutil.LogReason(err))
		}
	}
	for rowIdx, row := range rows[1:] {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if fileColIdx >= len(row) {
			continue
		}
		path := strings.TrimSpace(row[fileColIdx])
		if path == "" {
			continue
		}
		f, err := src.OpenContained(path)
		if err != nil {
			logReadError(rowIdx+1, path, err)
			continue
		}
		info, err := f.Stat()
		f.Close()
		if err != nil {
			logReadError(rowIdx+1, path, err)
			continue
		}
		if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maxStravaScanMediaBytes {
			continue
		}
		candidates = append(candidates, stravaMediaCandidate{path, info.Size(), rowIdx + 1})
		if _, ok := seenSizes[info.Size()]; !ok {
			seenSizes[info.Size()] = struct{}{}
			sizes = append(sizes, info.Size())
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	stored, err := h.DB.ActivityPhotoSizesAmong(ctx, userID, sizes)
	if err != nil || len(stored) == 0 {
		return 0, err
	}
	existing := 0
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, ok := stored[candidate.size]; !ok {
			continue
		}
		hash, err := stravaMediaFileHash(ctx, src, candidate)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			logReadError(candidate.row, candidate.path, err)
			continue
		}
		known, err := h.DB.ActivityPhotoExistsBySizeAndHash(ctx, userID, candidate.size, hash)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, err
		}
		if known {
			existing++
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return existing, nil
}

func stravaMediaFileHash(ctx context.Context, src stravaMediaScanSource, candidate stravaMediaCandidate) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := src.OpenContained(candidate.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != candidate.size {
		return "", io.ErrUnexpectedEOF
	}
	return hashStravaMedia(ctx, f, candidate.size)
}

type stravaMediaContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r stravaMediaContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func hashStravaMedia(ctx context.Context, reader io.Reader, size int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if size < 0 || size > maxStravaScanMediaBytes {
		return "", importdiag.ErrFileTooLarge
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(stravaMediaContextReader{ctx, reader}, size+1))
	// In particular, cancellation during the final read must not return a
	// successful hash, even if the reader returned all bytes together with EOF.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	if n != size {
		return "", io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// stravaCSVHeader builds a column-name → column-index map from a Strava CSV header row.
// Delegates to the strava package's csvHeader which handles EN↔DE aliases.
func stravaCSVHeader(row []string) map[string]int {
	return strava.CSVHeader(row)
}

// UploadStravaZIPScan accepts a ZIP upload, extracts it to a temp directory, runs a scan
// (without starting the import) and returns the scan result + the temp dir path so the
// frontend can show the config wizard before the actual import begins.
//
// POST /api/v1/import/strava/upload-zip-scan
// Body: multipart/form-data { file: <export.zip> }
func (h *Handler) UploadStravaZIPScan(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	tmpDir, ok := parseUploadedZIP(w, r, userID, r.URL.Path)
	if !ok {
		return
	}

	source, ok := h.openImportSource(w, r, userID, tmpDir, true)
	if !ok {
		return
	}
	defer source.Close()
	scanResult, ok := h.scanStravaSource(w, r, userID, source)
	if !ok {
		// Nobody learns the path of this upload, so nothing can use it anymore.
		_ = source.RemoveUpload()
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"source_path": tmpDir,
		"scan_result": scanResult,
	})
}
