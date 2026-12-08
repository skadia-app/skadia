package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// OSMUpdateReporter is the progress surface the OSM update work reports to.
// It is the subset of the scheduled job engine's reporter that the update
// needs; the legacy job rows of the manual handlers get it through
// legacyUpdateProgress.
type OSMUpdateReporter interface {
	SetPhase(phase string)
	SetTotal(total int64)
	SetProgress(current int64)
	SetMessage(code string, params map[string]any)
	// BeginUnit starts the next region: it restarts the runtime clock with
	// limit. 0 means the default limit of the run, OSMUpdateNoLimit none.
	BeginUnit(label string, limit time.Duration)
}

// OSMUpdateNoLimit is the limit passed to OSMUpdateReporter.BeginUnit when
// the time limit per region is switched off (setting 0).
const OSMUpdateNoLimit = tasks.NoLimit

// osmUpdateSecondsPerMB is the per-megabyte share of a region's time limit:
// the limit is the larger of the configured hours and this many seconds per
// megabyte (10^6 bytes) of the region's source file.
const osmUpdateSecondsPerMB = 30

// osmUpdateBackend is the work an update performs on a region's files and
// OSM tables. Production uses the OSM pipeline; tests substitute a fake.
type osmUpdateBackend interface {
	Region(regionID string) (osmregions.Region, bool)
	Patch(ctx context.Context, pbfPath, replicationURL string, lastSeq int) (int, error)
	Import(ctx context.Context, reg osmregions.Region, config osmregions.PipelineConfig, reporter osmregions.ProgressReporter) bool
	Enrich(ctx context.Context, regionFilter string, reporter osmregions.ProgressReporter)
}

type pipelineUpdateBackend struct {
	pipeline *osmregions.Pipeline
}

func (b pipelineUpdateBackend) Region(regionID string) (osmregions.Region, bool) {
	return osmregions.RegionByID(regionID)
}

func (b pipelineUpdateBackend) Patch(ctx context.Context, pbfPath, replicationURL string, lastSeq int) (int, error) {
	return osmregions.PatchPBF(ctx, pbfPath, replicationURL, lastSeq)
}

func (b pipelineUpdateBackend) Import(ctx context.Context, reg osmregions.Region, config osmregions.PipelineConfig, reporter osmregions.ProgressReporter) bool {
	return b.pipeline.RunPerRegion(ctx, reg, config, reporter)
}

func (b pipelineUpdateBackend) Enrich(ctx context.Context, regionFilter string, reporter osmregions.ProgressReporter) {
	b.pipeline.RunEnrichmentAndSplitting(ctx, regionFilter, reporter)
}

// osmUpdateBackendOverride replaces the pipeline in tests. Tests that set it
// must not run in parallel.
var osmUpdateBackendOverride func(h *Handler) osmUpdateBackend

func (h *Handler) osmUpdateBackend() osmUpdateBackend {
	if osmUpdateBackendOverride != nil {
		return osmUpdateBackendOverride(h)
	}
	return pipelineUpdateBackend{pipeline: &osmregions.Pipeline{
		Pool:    h.DB.Pool,
		DataDir: h.Config.OSMDataDir,
		DBURL:   os.Getenv("DATABASE_URL"),
	}}
}

// osmUpdateRegion is an imported region that can be patched incrementally.
type osmUpdateRegion struct {
	RegionID        string
	Label           string
	ReplURL         string
	PBFPath         string
	LastSeq         int
	PBFSizeBytes    int64
	ImportDurationS *int
	UpdateDurationS *int
	ImportedAt      time.Time
	LastUpdatedAt   *time.Time
}

// osmUpdateRegionColumns and scanOSMUpdateRegion read one osmUpdateRegion.
const osmUpdateRegionColumns = `region_id, label, replication_url, pbf_path, last_sequence_number,
	COALESCE(pbf_size_bytes, 0), import_duration_s, update_duration_s, imported_at, last_updated_at`

// osmUpdatePatchableWhere selects imported regions with what an incremental
// update needs.
const osmUpdatePatchableWhere = `status = 'imported' AND replication_url IS NOT NULL AND pbf_path IS NOT NULL`

func scanOSMUpdateRegion(row pgx.Row) (osmUpdateRegion, error) {
	var r osmUpdateRegion
	err := row.Scan(&r.RegionID, &r.Label, &r.ReplURL, &r.PBFPath, &r.LastSeq,
		&r.PBFSizeBytes, &r.ImportDurationS, &r.UpdateDurationS, &r.ImportedAt, &r.LastUpdatedAt)
	return r, err
}

// loadPatchableOSMRegions returns all imported, patchable regions, the ones
// updated longest ago first.
func (h *Handler) loadPatchableOSMRegions(ctx context.Context) ([]osmUpdateRegion, error) {
	rows, err := h.DB.Pool.Query(ctx, `
		SELECT `+osmUpdateRegionColumns+`
		FROM osm_import_regions
		WHERE `+osmUpdatePatchableWhere+`
		ORDER BY COALESCE(last_updated_at, imported_at), region_id`)
	if err != nil {
		return nil, fmt.Errorf("load patchable regions: %w", err)
	}
	defer rows.Close()
	var regions []osmUpdateRegion
	for rows.Next() {
		r, err := scanOSMUpdateRegion(rows)
		if err != nil {
			return nil, fmt.Errorf("scan patchable region: %w", err)
		}
		regions = append(regions, r)
	}
	return regions, rows.Err()
}

// regionUpdateResult names how the update of one region ended.
type regionUpdateResult string

const (
	regionUpdated          regionUpdateResult = "updated"
	regionNeedsRedownload  regionUpdateResult = "needs_redownload"
	regionPatchFailed      regionUpdateResult = "patch_failed"
	regionNotInCatalog     regionUpdateResult = "not_in_catalog"
	regionImportFailed     regionUpdateResult = "import_failed"
	regionEnrichmentFailed regionUpdateResult = "enrichment_failed"
)

// regionUpdateOutcome is the result of updateRegion. MessageCode and Params
// describe it for job metadata; Error is the legacy error text.
type regionUpdateOutcome struct {
	RegionID    string
	Result      regionUpdateResult
	Stopped     bool // the run's context was cancelled during the update
	NewSeq      int
	MessageCode string
	Params      map[string]any
	Error       string
	Duration    time.Duration
}

func (o regionUpdateOutcome) failed() bool { return o.Result != regionUpdated }

// pipelineProgress lets the pipeline report phase and progress to an
// OSMUpdateReporter. Fail and Complete are captured by the regionReporter
// that wraps it, so the pipeline never ends a job row.
type pipelineProgress struct{ r OSMUpdateReporter }

func (p pipelineProgress) SetPhase(phase string)     { p.r.SetPhase(phase) }
func (p pipelineProgress) SetTotal(total int64)      { p.r.SetTotal(total) }
func (p pipelineProgress) SetProgress(current int64) { p.r.SetProgress(current) }
func (p pipelineProgress) Fail(string)               {}
func (p pipelineProgress) Complete()                 {}

// legacyUpdateProgress reports an update to the job row of a manual handler.
// Messages and units are not recorded: the handler writes the outcome to its
// row itself once the work has returned.
type legacyUpdateProgress struct{ r *jobReporter }

func (p legacyUpdateProgress) SetPhase(phase string)                   { p.r.SetPhase(phase) }
func (p legacyUpdateProgress) SetTotal(total int64)                    { p.r.SetTotal(total) }
func (p legacyUpdateProgress) SetProgress(current int64)               { p.r.SetProgress(current) }
func (p legacyUpdateProgress) SetMessage(string, map[string]any)       {}
func (p legacyUpdateProgress) BeginUnit(label string, _ time.Duration) {}

// shortDBContext bounds a status write that must happen even when the work's
// context is already cancelled.
func shortDBContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// updateRegion patches one region's source file, reimports it with the
// region's own stored categories, records the new sequence and enriches it.
// It writes region state only (status, sequence, timestamps), never job row
// state. A non-nil error accompanies every outcome that is not
// regionUpdated.
func (h *Handler) updateRegion(ctx context.Context, region osmUpdateRegion, progress OSMUpdateReporter) (regionUpdateOutcome, error) {
	defer capabilities.InvalidateCache()
	start := time.Now()
	backend := h.osmUpdateBackend()
	out := regionUpdateOutcome{RegionID: region.RegionID}
	fail := func(result regionUpdateResult, code string, params map[string]any, errText string) (regionUpdateOutcome, error) {
		out.Result = result
		out.MessageCode = code
		out.Params = params
		out.Error = errText
		out.Stopped = ctx.Err() != nil
		out.Duration = time.Since(start)
		return out, fmt.Errorf("region %s: %s", region.RegionID, errText)
	}
	regionParams := map[string]any{"region_id": region.RegionID}

	slog.Info("osm update: starting", "region", region.RegionID, "seq", region.LastSeq)

	// Patch the source file (download diffs and apply them).
	progress.SetPhase("patch")
	if _, err := os.Stat(region.PBFPath); err != nil {
		slog.Warn("osm update: PBF missing", "region", region.RegionID, "path", region.PBFPath)
		return fail(regionPatchFailed, "admin.osm.update.patch_failed",
			map[string]any{"region_id": region.RegionID, "error": err.Error()}, err.Error())
	}
	newSeq, err := backend.Patch(ctx, region.PBFPath, region.ReplURL, region.LastSeq)
	if errors.Is(err, osmregions.ErrTooOld) {
		slog.Warn("osm update: PBF too old for incremental update", "region", region.RegionID)
		// Recovery path: the admin re-imports the region; the import works from
		// any previous status.
		dbCtx, cancel := shortDBContext()
		_, _ = h.DB.Pool.Exec(dbCtx, `UPDATE osm_import_regions SET status = 'needs_redownload' WHERE region_id = $1`, region.RegionID)
		cancel()
		return fail(regionNeedsRedownload, "admin.osm.update.pbf_too_old", regionParams,
			"PBF zu alt für inkrementelles Update — bitte neu herunterladen")
	}
	if err != nil {
		if ctx.Err() != nil {
			slog.Info("osm update: patch stopped", "region", region.RegionID, "cause", context.Cause(ctx))
		} else {
			slog.Error("osm update: patch failed", "region", region.RegionID, "error", err)
		}
		return fail(regionPatchFailed, "admin.osm.update.patch_failed",
			map[string]any{"region_id": region.RegionID, "error": err.Error()}, err.Error())
	}

	reg, ok := backend.Region(region.RegionID)
	if !ok {
		slog.Error("osm update: region not in catalog", "region", region.RegionID)
		return fail(regionNotInCatalog, "admin.osm.update.region_not_in_catalog", regionParams,
			"Region nicht im Katalog: "+region.RegionID)
	}

	// Remember what the import overwrites when it starts, so that a stopped
	// import leaves the region as it was: its old rows stay complete until
	// the import replaces them in one transaction.
	var (
		categories     []string
		prevStatus     string
		prevImportedAt time.Time
		prevUpdatedAt  *time.Time
	)
	if err := h.DB.Pool.QueryRow(ctx, `
		SELECT categories, status, imported_at, last_updated_at
		FROM osm_import_regions WHERE region_id = $1`, region.RegionID).
		Scan(&categories, &prevStatus, &prevImportedAt, &prevUpdatedAt); err != nil {
		return fail(regionImportFailed, "", regionParams, "Region konnte nicht gelesen werden: "+err.Error())
	}
	if len(categories) == 0 {
		categories = allCategoryIDs()
	}

	// Full reimport from the patched file with the region's own categories.
	importReporter := &regionReporter{inner: pipelineProgress{progress}}
	if !backend.Import(ctx, reg, osmregions.PipelineConfig{Categories: categories}, importReporter) {
		dbCtx, cancel := shortDBContext()
		defer cancel()
		if ctx.Err() != nil {
			slog.Info("osm update: import stopped", "region", region.RegionID, "cause", context.Cause(ctx))
			_, _ = h.DB.Pool.Exec(dbCtx, `
				UPDATE osm_import_regions SET status = $2, imported_at = $3
				WHERE region_id = $1`, region.RegionID, prevStatus, prevImportedAt)
			errText := "cancelled"
			if cause := context.Cause(ctx); cause != nil {
				errText = cause.Error()
			}
			return fail(regionImportFailed, importReporter.lastCode, importReporter.lastParams, errText)
		}
		slog.Error("osm update: reimport failed", "region", region.RegionID, "error", importReporter.lastErr)
		_, _ = h.DB.Pool.Exec(dbCtx, `UPDATE osm_import_regions SET status = 'failed' WHERE region_id = $1`, region.RegionID)
		errText := importReporter.lastErr
		if errText == "" {
			errText = "Reimport fehlgeschlagen"
		}
		return fail(regionImportFailed, importReporter.lastCode, importReporter.lastParams, errText)
	}

	// Patched sequence: the patch does not rewrite the file's replication
	// header, so the import stored the old one. Written even when the
	// context has just been cancelled, since the file is already patched.
	out.NewSeq = newSeq
	dbCtx, cancel := shortDBContext()
	_, err = h.DB.Pool.Exec(dbCtx, `
		UPDATE osm_import_regions SET last_sequence_number = $1, last_updated_at = now()
		WHERE region_id = $2`, newSeq, region.RegionID)
	cancel()
	if err != nil {
		slog.Error("osm update: sequence write failed", "region", region.RegionID, "error", err)
	}

	// Enrichment, synchronously and for this region only.
	progress.SetPhase("enrichment")
	enrichReporter := &regionReporter{inner: pipelineProgress{progress}}
	backend.Enrich(ctx, region.RegionID, enrichReporter)
	if enrichReporter.failed || ctx.Err() != nil {
		errText := "Reimport OK, Enrichment fehlgeschlagen"
		if enrichReporter.lastErr != "" {
			errText += ": " + enrichReporter.lastErr
		} else if ctx.Err() != nil {
			errText += ": cancelled"
		}
		if ctx.Err() != nil {
			// The region is not done: neither a continuation of a stopped
			// run nor the freshness rule may pass over it, so both of its
			// times go back (the reimport has set imported_at to its start).
			dbCtx, cancel := shortDBContext()
			_, _ = h.DB.Pool.Exec(dbCtx, `
				UPDATE osm_import_regions SET last_updated_at = $2, imported_at = $3 WHERE region_id = $1`,
				region.RegionID, prevUpdatedAt, prevImportedAt)
			cancel()
		}
		slog.Error("osm update: enrichment failed", "region", region.RegionID, "error", enrichReporter.lastErr)
		return fail(regionEnrichmentFailed, "admin.osm.update.enrichment_failed", regionParams, errText)
	}

	out.Result = regionUpdated
	out.Duration = time.Since(start)
	out.MessageCode = "admin.osm.update.completed"
	out.Params = map[string]any{"region_id": region.RegionID, "sequence_number": newSeq}
	dbCtx, cancel = shortDBContext()
	_, err = h.DB.Pool.Exec(dbCtx, `UPDATE osm_import_regions SET update_duration_s = $2 WHERE region_id = $1`,
		region.RegionID, int(out.Duration.Seconds()))
	cancel()
	if err != nil {
		slog.Warn("osm update: duration write failed", "region", region.RegionID, "error", err)
	}
	slog.Info("osm update: completed", "region", region.RegionID, "new_seq", newSeq)
	return out, nil
}

// updateRegionsOptions shape a loop of updateRegions.
type updateRegionsOptions struct {
	// Proceed is asked before each region; false stops the loop and leaves
	// the remaining regions. nil = always proceed.
	Proceed func() bool
	// UnitLimit is the limit passed to BeginUnit for a region; nil = 0.
	UnitLimit func(osmUpdateRegion) time.Duration
}

// updateRegions updates the regions one after another, each completely
// (patch, import with its own categories, sequence, enrichment) before the
// next one starts. Outcomes are returned in order for the regions that were
// started; the regions after them were left behind (stopped context or
// Proceed false). The error is the context's cause when the context was
// cancelled, otherwise a summary when any region failed.
func (h *Handler) updateRegions(ctx context.Context, regions []osmUpdateRegion, progress OSMUpdateReporter, opts updateRegionsOptions) ([]regionUpdateOutcome, error) {
	outcomes := make([]regionUpdateOutcome, 0, len(regions))
	var failed []string
	for i, region := range regions {
		if ctx.Err() != nil {
			break
		}
		if opts.Proceed != nil && !opts.Proceed() {
			slog.Info("osm update: leaving regions for a later run", "left", len(regions)-i)
			break
		}
		var limit time.Duration
		if opts.UnitLimit != nil {
			limit = opts.UnitLimit(region)
		}
		progress.BeginUnit(region.RegionID, limit)
		slog.Info("osm update: region", "region", region.RegionID, "index", i+1, "total", len(regions))
		out, err := h.updateRegion(ctx, region, progress)
		outcomes = append(outcomes, out)
		if err != nil {
			failed = append(failed, region.RegionID)
		}
	}
	if ctx.Err() != nil {
		return outcomes, fmt.Errorf("osm update stopped: %w", context.Cause(ctx))
	}
	if len(failed) > 0 {
		return outcomes, fmt.Errorf("osm update failed for %d of %d regions: %s",
			len(failed), len(outcomes), strings.Join(failed, ", "))
	}
	return outcomes, nil
}
