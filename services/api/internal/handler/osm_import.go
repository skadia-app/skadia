package handler

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Kategorie-Definitionen: ID → betroffene Tabellen.
// Kategorien die in osm_pois landen, werden mit einem DELETE-Filter gelöscht (kein TRUNCATE).
var osmCategories = map[string][]string{
	"summits":        {"osm_pois"},
	"passes":         {"osm_pois"},
	"settlements":    {"osm_pois"},
	"gastronomy":     {"osm_pois"},
	"accommodation":  {"osm_pois"},
	"infrastructure": {"osm_pois"},
	"transport":      {"osm_pois"},
	"viewpoints":     {"osm_pois"},
	"shops":          {"osm_pois"},
	"sport":          {"osm_pois"},
	"camping":        {"osm_pois"},
	"information":    {"osm_pois"},
	"landmarks":      {"osm_pois"},
	"religion":       {"osm_pois"},
	"ways":           {"osm_ways"},
	"waterways":      {"osm_waterways", "osm_waters"},
	"forests":        {"osm_forests"},
	"glaciers":       {"osm_glaciers"},
	"wetlands":       {"osm_wetlands"},
	"boundaries":     {"osm_boundaries"},
	"pistes":         {"osm_pistes", "osm_piste_areas"},
	"lifts":          {"osm_lifts"},
	"ferries":        {}, // shares osm_ways — cleared via DELETE WHERE highway='ferry'
	"climbing":       {}, // shares osm_ways — cleared via DELETE WHERE highway='via_ferrata'
	"routes":         {"osm_routes"},
	"landuse":        {"osm_landuse"},
	"railways":       {"osm_railways"},
	"wind_turbines":  {"osm_pois"},
}

type osmImportRequest struct {
	Regions       []string `json:"regions"`
	Categories    []string `json:"categories"`
	BuildBRouter  bool     `json:"build_brouter"`
	RunEnrichment *bool    `json:"run_enrichment"` // nil = true (backwards compatible)
	BuildTiles    bool     `json:"build_tiles"`    // opt-in, default false
	BuildCoverage bool     `json:"build_coverage"` // opt-in, build coverage grids after import
	DownloadDEM   bool     `json:"download_dem"`   // download GLO-30 HGT tiles for selected regions
}

func (r osmImportRequest) shouldRunEnrichment() bool {
	return r.RunEnrichment == nil || *r.RunEnrichment
}

// CancelOSMImport bricht einen laufenden OSM-Import ab.
// POST /api/v1/admin/osm-import/cancel/{jobID}
func (h *Handler) CancelOSMImport(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	jobID := chi.URLParam(r, "jobID")
	if jobID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing job ID", r.URL.Path)
		return
	}
	// With the scheduler running, the cancel request reaches the job on
	// whichever instance owns it; the job then ends its own row.
	if e := tasks.Default(); e != nil {
		if err := e.CancelRun(r.Context(), jobID); err != nil {
			if te, ok := tasks.AsError(err); ok {
				httputil.WriteJSON(w, te.HTTPStatus(), map[string]string{"error": te.Code})
				return
			}
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
		return
	}
	_, err := h.DB.Pool.Exec(r.Context(),
		`UPDATE background_jobs SET status = 'failed',
		 finished_at = now(), error = COALESCE(error, 'cancelled')
		 WHERE id = $1 AND status IN ('running', 'pending')`, jobID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	shutdown.Cancel(jobID)
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

// ListOSMRegions gibt den Regions-Katalog zurück.
// GET /api/v1/admin/osm-regions
func (h *Handler) ListOSMRegions(w http.ResponseWriter, r *http.Request) {
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"regions": osmregions.Regions})
}

// StartOSMImport startet einen asynchronen OSM-Import-Job.
// POST /api/v1/admin/osm-import/start
func (h *Handler) StartOSMImport(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[osmImportRequest](w, r)
	if !ok {
		return
	}
	if len(req.Regions) == 0 || len(req.Categories) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "regions and categories required", r.URL.Path)
		return
	}

	// Regions validieren
	var validRegions []osmregions.Region
	for _, id := range req.Regions {
		reg, ok := osmregions.RegionByID(id)
		if !ok {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unknown region: "+id, r.URL.Path)
			return
		}
		validRegions = append(validRegions, reg)
	}

	// Kategorien validieren
	for _, cat := range req.Categories {
		if _, ok := osmCategories[cat]; !ok {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unknown category: "+cat, r.URL.Path)
			return
		}
	}

	// Dependency check: tiles require DEM (unless already present)
	if req.BuildTiles && !req.DownloadDEM {
		demDir := h.Config.DEMDataDir
		hgtDir := filepath.Join(demDir, "glo30")
		entries, _ := os.ReadDir(hgtDir)
		hasHGT := false
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".hgt") {
				hasHGT = true
				break
			}
		}
		if !hasHGT {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
				"Tiles benötigen DEM-Höhendaten. Aktiviere 'DEM herunterladen' oder lade DEM-Daten manuell herunter.", r.URL.Path)
			return
		}
	}

	// Dependency check: tiles require enrichment
	if req.BuildTiles && !req.shouldRunEnrichment() {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			"Tiles benötigen Enrichment. build_tiles=true und run_enrichment=false können nicht kombiniert werden.", r.URL.Path)
		return
	}

	// Dependency check: tiles require coverage when coverage is requested (coverage must precede tiles)
	// Coverage itself has no enrichment dependency — it reads OSM tables populated during import.

	// Region-Namen für entity_name zusammenstellen
	var labels []string
	var totalSizeMB int
	for _, reg := range validRegions {
		labels = append(labels, reg.Label)
		totalSizeMB += reg.SizeMB
	}
	entityName := strings.Join(labels, ", ")

	// Initialer progress_total = geschätzte Gesamtgröße in Bytes (int64, kann >2 GB sein)
	progressTotal := int64(totalSizeMB) * 1024 * 1024

	jobID, busy, err := h.insertGeodataJob(r.Context(), userID, "osm_import", nil, &entityName, progressTotal)
	if err != nil {
		slog.Error("failed to insert osm import job", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if busy {
		writeGeodataBusy(w, "osm_import")
		return
	}

	tasks.GoJob(jobID, func(ctx context.Context) {
		h.runOSMImport(ctx, jobID, userID, validRegions, req)
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

func (h *Handler) runOSMImport(ctx context.Context, jobID, userID string, regions []osmregions.Region, req osmImportRequest) {
	defer capabilities.InvalidateCache()

	pipeline := &osmregions.Pipeline{
		Pool:    h.DB.Pool,
		DataDir: h.Config.OSMDataDir,
		DBURL:   os.Getenv("DATABASE_URL"),
	}
	mainReporter := &jobReporter{db: h.DB, jobID: jobID, stop: ctx}

	var succeededRegions []osmregions.Region
	var failedRegionIDs []string
	var failedRegionDetails []string
	var lastFailedCode string
	var lastFailedParams map[string]any

	for i, reg := range regions {
		if ctx.Err() != nil {
			break
		}
		mainReporter.SetPhase(fmt.Sprintf("region_%d_%s", i+1, reg.ID))
		slog.Info("osm import: importing region", "region", reg.ID, "index", i+1, "total", len(regions))

		regReporter := &regionReporter{inner: mainReporter}
		if pipeline.RunPerRegion(ctx, reg, osmregions.PipelineConfig{
			Categories:   req.Categories,
			BuildBRouter: req.BuildBRouter,
		}, regReporter) {
			succeededRegions = append(succeededRegions, reg)
		} else {
			failedRegionIDs = append(failedRegionIDs, reg.ID)
			if regReporter.lastErr != "" {
				failedRegionDetails = append(failedRegionDetails, fmt.Sprintf("%s: %s", reg.ID, regReporter.lastErr))
			} else {
				failedRegionDetails = append(failedRegionDetails, reg.ID)
			}
			if regReporter.lastCode != "" {
				lastFailedCode = regReporter.lastCode
				lastFailedParams = regReporter.lastParams
			}
			slog.Error("osm import: region failed, continuing with next",
				"region", reg.ID, "error", regReporter.lastErr)
			ctx5s, cancel5s := context.WithTimeout(context.Background(), 5*time.Second)
			h.DB.Pool.Exec(ctx5s,
				`UPDATE osm_import_regions SET status = 'failed' WHERE region_id = $1`, reg.ID)
			cancel5s()
			if strings.Contains(regReporter.lastErr, "Korruption") || strings.Contains(regReporter.lastErr, "XX0") {
				ctx5s, cancel5s := context.WithTimeout(context.Background(), 5*time.Second)
				_ = h.DB.CreateNotificationKeyed(ctx5s, userID, "error",
					"OSM import database issue",
					fmt.Sprintf("Region %s: %s", reg.Label, regReporter.lastErr),
					"notifications.osmImport.databaseIssue",
					map[string]any{
						"region": reg.Label,
						"error":  regReporter.lastErr,
					})
				cancel5s()
			}
		}
	}

	if ctx.Err() != nil {
		slog.Info("osm import: cancelled, skipping post-processing", "job_id", jobID)
		mainReporter.Fail(legacyJobStopCode(ctx))
		return
	}

	if len(succeededRegions) == 0 && len(failedRegionIDs) > 0 {
		if len(failedRegionIDs) == 1 && lastFailedCode != "" {
			mainReporter.SetMessageCode(lastFailedCode, lastFailedParams)
		}
		mainReporter.Fail("Alle Regionen fehlgeschlagen: " + strings.Join(failedRegionDetails, "; "))
		return
	}

	var jobWarnings []string
	if len(failedRegionIDs) > 0 {
		partialFailMsg := fmt.Sprintf("%d/%d Regionen importiert. Fehlgeschlagen: %s",
			len(succeededRegions), len(regions), strings.Join(failedRegionDetails, "; "))
		jobWarnings = append(jobWarnings, partialFailMsg)
		slog.Warn("osm import: partial success",
			"succeeded", len(succeededRegions), "failed", failedRegionIDs)
		ctx5s, cancel5s := context.WithTimeout(context.Background(), 5*time.Second)
		_ = h.DB.CreateNotificationKeyed(ctx5s, userID, "warning",
			"OSM import partially failed",
			partialFailMsg,
			"notifications.osmImport.partialFailure",
			map[string]any{
				"succeeded":     len(succeededRegions),
				"total":         len(regions),
				"failedRegions": strings.Join(failedRegionIDs, ", "),
			})
		cancel5s()
	}

	if req.BuildBRouter && len(succeededRegions) > 0 && ctx.Err() == nil {
		segmentsDir := h.Config.BRouterSegmentsDir
		mainReporter.SetPhase("brouter_segments")
		mainReporter.SetTotal(0)
		mainReporter.SetProgress(0)
		slog.Info("osm import: building BRouter segments", "dir", segmentsDir)
		if err := pipeline.BuildBRouterSegments(ctx, osmregions.BRouterPaths{
			ProfilesDir: h.Config.BRouterProfilesDir,
			DEMDir:      h.Config.DEMDataDir,
		}, succeededRegions, pipeline.DataDir, segmentsDir, mainReporter); err != nil {
			slog.Error("osm import: BRouter segment build failed", "error", err)
			jobWarnings = append(jobWarnings, "BRouter segments: "+err.Error())
		}
	}

	// DEM Download (before enrichment, tiles need it)
	if req.DownloadDEM && len(succeededRegions) > 0 && ctx.Err() == nil {
		mainReporter.SetPhase("dem_download")
		demDir := h.Config.DEMDataDir
		cfg := dem.DefaultGLO30(demDir)

		// Collect cells for all succeeded regions
		cellSet := make(map[dem.HGTCell]bool)
		for _, reg := range succeededRegions {
			bbox := [4]float64{reg.MinLat, reg.MinLon, reg.MaxLat, reg.MaxLon}
			for _, c := range dem.HGTCellsForBBox(bbox) {
				cellSet[c] = true
			}
		}
		var cells []dem.HGTCell
		for c := range cellSet {
			cells = append(cells, c)
		}

		demTracker := newDEMProgressTracker(mainReporter, int64(len(cells)))
		slog.Info("osm import: downloading DEM tiles", "cells", len(cells))
		result, err := dem.DownloadMissingTiles(ctx, cfg, cells, demTracker.Update)
		if err != nil {
			slog.Error("osm import: DEM download failed", "error", err)
			// Non-fatal: continue with import, tiles will be built without DEM correction
			jobWarnings = append(jobWarnings, "DEM download: "+err.Error())
		} else {
			demTracker.Finish()
			slog.Info("osm import: DEM download complete",
				"downloaded", result.Downloaded, "skipped", result.Skipped,
				"ocean", result.OceanSkip, "failed", result.Failed)
		}
	}

	if ctx.Err() != nil {
		slog.Info("osm import: cancelled before post-processing", "job_id", jobID)
		mainReporter.Fail(legacyJobStopCode(ctx))
		return
	}

	// Pipeline post-processing:
	// - When BuildTiles is true: Enrichment (sync) → Coverage (sync) → Tiles (sync).
	// - When BuildTiles is false: Coverage (sync, reads OSM tables) → Enrichment (async)
	//   so async enrichment never races with synchronous coverage generation.
	// Keep the main osm_import job running until all synchronous post-processing
	// phases complete so we never mutate a completed job row or allow overlapping
	// batch updates while coverage/tiles are reading OSM tables.
	waysImported := slices.Contains(req.Categories, "ways") && len(succeededRegions) > 0

	regionIDs := make([]string, len(succeededRegions))
	for i, r := range succeededRegions {
		regionIDs[i] = r.ID
	}
	regionFilter := strings.Join(regionIDs, ",")

	var enrichmentFailed bool

	// Synchronous Enrichment (required before Tiles)
	if req.BuildTiles && req.shouldRunEnrichment() && waysImported {
		mainReporter.SetPhase("enrichment")
		mainReporter.SetTotal(0)
		mainReporter.SetProgress(0)
		enrichName := "Enrichment + Splitting"
		enrichJobID, err := h.DB.InsertBackgroundJob(context.Background(), userID,
			"osm_enrichment", nil, &enrichName, 100)
		if err != nil {
			slog.Error("osm import: failed to create enrichment job", "error", err)
			enrichmentFailed = true
			jobWarnings = append(jobWarnings, "Enrichment konnte nicht gestartet werden: "+err.Error())
		} else {
			enrichDone := make(chan struct{})
			var enrichReporter *jobReporter
			tasks.GoJob(enrichJobID, func(enrichCtx context.Context) {
				defer close(enrichDone)
				enrichReporter = &jobReporter{db: h.DB, jobID: enrichJobID, stop: enrichCtx}
				stopParent := context.AfterFunc(ctx, func() {
					shutdown.Cancel(enrichJobID)
				})
				defer stopParent()
				pipeline.RunEnrichmentAndSplitting(enrichCtx, regionFilter, enrichReporter)
				failStoppedJob(enrichCtx, enrichReporter)
			})
			<-enrichDone
			enrichmentFailed = enrichReporter.failed || ctx.Err() != nil
			if enrichmentFailed && ctx.Err() == nil {
				slog.Error("osm import: enrichment failed, skipping tile build")
				jobWarnings = append(jobWarnings, "Enrichment fehlgeschlagen — Routing-Tiles übersprungen")
			}
		}
	}

	// Coverage-Grids (must run before Tiles — Tiles need DiskCoverageReader)
	var coverageFailed bool
	if req.BuildCoverage && waysImported && ctx.Err() == nil {
		coverageName := "Coverage-Grids"
		coverageJobID, created, err := h.DB.InsertBackgroundJobGuarded(context.Background(), userID,
			"coverage_build", nil, &coverageName, 0)
		if err != nil {
			slog.Error("osm import: failed to create coverage build job", "error", err)
			coverageFailed = true
			jobWarnings = append(jobWarnings, "Coverage-Grids konnten nicht gestartet werden: "+err.Error())
		} else if !created {
			slog.Warn("osm import: coverage build already running, skipping")
		} else {
			mainReporter.SetPhase("coverage")
			mainReporter.SetTotal(0)
			mainReporter.SetProgress(0)
			graphPath := h.Config.RoutingGraphPath
			coverageDir := filepath.Join(filepath.Dir(graphPath), "coverage")

			// Compute union BBox filter (minLat, minLon, maxLat, maxLon)
			filterBBox := [4]float64{90, 180, -90, -180}
			for _, reg := range succeededRegions {
				filterBBox[0] = min(filterBBox[0], reg.MinLat)
				filterBBox[1] = min(filterBBox[1], reg.MinLon)
				filterBBox[2] = max(filterBBox[2], reg.MaxLat)
				filterBBox[3] = max(filterBBox[3], reg.MaxLon)
			}

			opts := coverage.BuildCoverageOptions{
				BaseDir:    coverageDir,
				RegionBBox: filterBBox,
				Region:     succeededRegions[0].ID,
				Workers:    2,
			}
			progressFn := func(current, total int64) {
				if current == 0 && total > 0 {
					_ = h.DB.UpdateBackgroundJobTotal(context.Background(), coverageJobID, total)
				} else {
					_ = h.DB.UpdateBackgroundJobProgress(context.Background(), coverageJobID, current)
				}
			}
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("osm import: coverage build panicked", "error", r)
						_ = h.DB.CompleteBackgroundJob(context.Background(), coverageJobID, true, fmt.Sprintf("panic: %v", r))
						coverageFailed = true
						jobWarnings = append(jobWarnings, fmt.Sprintf("Coverage-Grids panic: %v", r))
					}
				}()
				err := coverage.RunBuildCoverage(ctx, h.DB.Pool, opts, progressFn)
				if err != nil {
					slog.Error("osm import: coverage build failed", "error", err)
					_ = h.DB.CompleteBackgroundJob(context.Background(), coverageJobID, true, legacyJobErrorText(ctx, err))
					coverageFailed = true
					jobWarnings = append(jobWarnings, "Coverage-Grids fehlgeschlagen: "+err.Error())
				} else {
					slog.Info("osm import: coverage build completed")
					_ = h.DB.CompleteBackgroundJob(context.Background(), coverageJobID, false, "")
				}
			}()
		}
	}

	// Asynchronous Enrichment when BuildTiles is false (after any synchronous Coverage)
	if !req.BuildTiles && req.shouldRunEnrichment() && waysImported && ctx.Err() == nil {
		enrichName := "Enrichment + Splitting"
		enrichJobID, err := h.DB.InsertBackgroundJob(context.Background(), userID,
			"osm_enrichment", nil, &enrichName, 100)
		if err != nil {
			slog.Error("osm import: failed to create enrichment job", "error", err)
			jobWarnings = append(jobWarnings, "Enrichment konnte nicht gestartet werden: "+err.Error())
		} else {
			tasks.GoJob(enrichJobID, func(enrichCtx context.Context) {
				enrichReporter := &jobReporter{db: h.DB, jobID: enrichJobID, stop: enrichCtx}
				pipeline.RunEnrichmentAndSplitting(enrichCtx, regionFilter, enrichReporter)
				failStoppedJob(enrichCtx, enrichReporter)
			})
		}
	}

	// Tiles (only if enrichment ran synchronously and succeeded, and coverage (if requested) succeeded)
	if req.BuildTiles && req.shouldRunEnrichment() && waysImported && !enrichmentFailed && (!req.BuildCoverage || !coverageFailed) && ctx.Err() == nil && h.GraphManager != nil {
		tilesName := "Routing Tiles"
		tilesJobID, err := h.DB.InsertBackgroundJob(context.Background(), userID,
			"tile_build", nil, &tilesName, 0)
		if err != nil {
			slog.Error("osm import: failed to create tile build job", "error", err)
			jobWarnings = append(jobWarnings, "Routing-Tiles konnten nicht gestartet werden: "+err.Error())
		} else {
			// BBox-Union for region filter
			filterBBox := [4]float64{180, 90, -180, -90}
			for _, reg := range succeededRegions {
				filterBBox[0] = min(filterBBox[0], reg.MinLon)
				filterBBox[1] = min(filterBBox[1], reg.MinLat)
				filterBBox[2] = max(filterBBox[2], reg.MaxLon)
				filterBBox[3] = max(filterBBox[3], reg.MaxLat)
			}

			graphPath := h.Config.RoutingGraphPath
			tileDir := filepath.Join(filepath.Dir(graphPath), "tiles")
			hgtDirs := dem.HGTDirsForConfig(h.Config.DEMDataDir)

			mainReporter.SetPhase("tiles")
			mainReporter.SetTotal(0)
			mainReporter.SetProgress(0)
			// Implicit force=true: fresh import data → stale tiles must be replaced
			err := h.GraphManager.RebuildTiles(ctx, h.DB.Pool, tileDir, 1_000_000_000,
				hgtDirs, 2, filterBBox, true,
				newTileBuildProgressCallback(h.DB, tilesJobID))
			if err != nil {
				slog.Error("osm import: tile build failed", "error", err)
				_ = h.DB.CompleteBackgroundJob(context.Background(), tilesJobID, true, legacyJobErrorText(ctx, err))
				jobWarnings = append(jobWarnings, "Routing-Tiles fehlgeschlagen: "+err.Error())
			} else {
				slog.Info("osm import: tile build completed", "job_id", tilesJobID)
				_ = h.DB.CompleteBackgroundJob(context.Background(), tilesJobID, false, "")
			}
		}
	}

	if ctx.Err() != nil {
		slog.Info("osm import: cancelled during post-processing", "job_id", jobID)
		mainReporter.Fail(legacyJobStopCode(ctx))
		return
	}
	mainReporter.CompleteWithError(strings.Join(jobWarnings, "; "))
}

type demProgressReporter interface {
	SetTotal(total int64)
	SetProgress(current int64)
}

// demProgressTracker serializes concurrent DownloadMissingTiles progress
// callbacks so progress_total is updated at most once to len(missing),
// progress_current advances monotonically, and Finish() never exceeds
// progress_total when most tiles were already cached.
type demProgressTracker struct {
	mu           sync.Mutex
	reporter     demProgressReporter
	initialTotal int64
	activeTotal  int64
	totalSet     bool
	lastProgress int64
}

func newDEMProgressTracker(reporter demProgressReporter, initialCells int64) *demProgressTracker {
	reporter.SetTotal(initialCells)
	reporter.SetProgress(0)
	return &demProgressTracker{
		reporter:     reporter,
		initialTotal: initialCells,
		activeTotal:  initialCells,
	}
}

func (t *demProgressTracker) Update(completed, total int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if total > 0 && !t.totalSet {
		t.totalSet = true
		t.activeTotal = total
		t.reporter.SetTotal(total)
	}
	if completed > t.lastProgress {
		t.lastProgress = completed
		t.reporter.SetProgress(completed)
	}
}

func (t *demProgressTracker) Finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.activeTotal > t.lastProgress {
		t.lastProgress = t.activeTotal
		t.reporter.SetProgress(t.activeTotal)
	}
}

type tileJobProgressUpdater interface {
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
	UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
}

// newTileBuildProgressCallback returns a RebuildTiles progress callback that
// resets progress_current and sets progress_total on discovery, updates phase
// for landmark preprocessing, and monotonically increments progress_current
// once per finished tile with serialized writes across concurrent workers.
func newTileBuildProgressCallback(updater tileJobProgressUpdater, jobID string) func(tileID uint32, step string, pct int) {
	var progressMu sync.Mutex
	var tilesBuilt atomic.Int64
	var countedTiles sync.Map // tileID -> true, prevents double-counting
	return func(tileID uint32, step string, pct int) {
		if step == "discovering" {
			progressMu.Lock()
			defer progressMu.Unlock()
			_ = updater.UpdateBackgroundJobProgress(context.Background(), jobID, 0)
			_ = updater.UpdateBackgroundJobTotal(context.Background(), jobID, int64(pct))
		} else if tileID == math.MaxUint32 {
			_ = updater.UpdateBackgroundJobPhase(context.Background(), jobID, step)
		} else if pct == 100 {
			if _, loaded := countedTiles.LoadOrStore(tileID, true); !loaded {
				progressMu.Lock()
				defer progressMu.Unlock()
				n := tilesBuilt.Add(1)
				_ = updater.UpdateBackgroundJobProgress(context.Background(), jobID, n)
			}
		}
	}
}

type jobReporterDB interface {
	UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
	CompleteBackgroundJob(ctx context.Context, jobID string, failed bool, errorText string) error
}

// jobReporter implements osmregions.ProgressReporter by delegating to background_jobs.
type jobReporter struct {
	db     *database.DB
	ops    jobReporterDB // optional override for unit tests
	jobID  string
	failed bool
	// stop is the job's context. Once it has ended, a failure the pipeline
	// reports is a consequence of the stop: the row ends with the stop code
	// (shutdown, cancelled, interrupted) instead of the pipeline's message,
	// so that a cancel or an orderly shutdown is not reported as a failure.
	stop context.Context
}

// stopCode returns the stop code of the job's context, or "" while it runs.
func (r *jobReporter) stopCode() string {
	if r == nil || r.stop == nil {
		return ""
	}
	return legacyJobStopCode(r.stop)
}

func (r *jobReporter) reporterOps() jobReporterDB {
	if r.ops != nil {
		return r.ops
	}
	return r.db
}

func (r *jobReporter) SetPhase(phase string) {
	_ = r.reporterOps().UpdateBackgroundJobPhase(context.Background(), r.jobID, phase)
}

func (r *jobReporter) SetTotal(total int64) {
	_ = r.reporterOps().UpdateBackgroundJobTotal(context.Background(), r.jobID, total)
}

func (r *jobReporter) SetProgress(current int64) {
	_ = r.reporterOps().UpdateBackgroundJobProgress(context.Background(), r.jobID, current)
}

func (r *jobReporter) Fail(errMsg string) {
	r.failed = true
	if code := r.stopCode(); code != "" {
		errMsg = code
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.reporterOps().CompleteBackgroundJob(dbCtx, r.jobID, true, errMsg)
}

func (r *jobReporter) Complete() {
	r.CompleteWithError("")
}

// CompleteWithError marks the job completed while optionally preserving a
// non-fatal warning/partial-failure message in background_jobs.error.
func (r *jobReporter) CompleteWithError(errMsg string) {
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.reporterOps().CompleteBackgroundJob(dbCtx, r.jobID, false, errMsg)
}

// failStoppedJob ends the row of a job whose context has ended with the stop
// code, unless the job's own code already ended it (the completion only
// matches a running row).
func failStoppedJob(ctx context.Context, r *jobReporter) {
	if code := legacyJobStopCode(ctx); code != "" {
		r.Fail(code)
	}
}

// regionReporter wraps a ProgressReporter and captures Fail() and
// SetMessageCode() calls locally instead of mutating the parent job row.
// This allows individual region/sub-phase failures without aborting a
// multi-region import or leaking status_code="failed" onto a running parent job.
type regionReporter struct {
	inner      osmregions.ProgressReporter
	failed     bool
	lastErr    string
	lastCode   string
	lastParams map[string]any
}

func (r *regionReporter) SetPhase(p string)   { r.inner.SetPhase(p) }
func (r *regionReporter) SetTotal(t int64)    { r.inner.SetTotal(t) }
func (r *regionReporter) SetProgress(c int64) { r.inner.SetProgress(c) }
func (r *regionReporter) Fail(msg string)     { r.failed = true; r.lastErr = msg }
func (r *regionReporter) Complete()           {}
func (r *regionReporter) SetMessageCode(code string, params map[string]any) {
	r.lastCode = code
	r.lastParams = params
}
