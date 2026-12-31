package osm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// Pipeline orchestrates OSM data import.
type Pipeline struct {
	Pool    *pgxpool.Pool
	DataDir string
	DBURL   string
	// CheckSchema verifies migration compatibility inside the caller's transaction.
	CheckSchema func(context.Context, pgx.Tx) error
	// memoryRoot holds the proc and cgroup files the import plan reads.
	// Nil means the host's own; tests set a fixed reading.
	memoryRoot fs.FS
}

// PipelineConfig holds per-run import settings.
type PipelineConfig struct {
	JobID        string // Set by the area worker. Only owned jobs may publish a first import.
	Categories   []string
	BuildBRouter bool
	// LocalPBFOnly imports the source file that is already on disk and never
	// downloads: the 7-day cache rule and the free-space check are skipped,
	// and a missing file fails with CodeSourceMissing. Used when a scheduled
	// job fetched the file itself.
	LocalPBFOnly bool
	// SkipDiskCheck skips the free-space check before a download (the
	// caller checked the space already, or the admin chose to start anyway).
	SkipDiskCheck bool
	// SourcePath overrides the source file path; "" means
	// <DataDir>/<region id>-latest.osm.pbf.
	SourcePath string
	// MemoryInterrupted is set only for an area whose previous worker
	// disappeared during the in-memory read.
	MemoryInterrupted bool
	// RecordRead persists each path before starting the process and closes
	// the in-memory window before any retry preparation or merge.
	RecordRead func(read ImportRead, readingMemory bool) error
}

// CodeSourceMissing is the failure code of RunPerRegion with LocalPBFOnly
// when the source file does not exist.
const CodeSourceMissing = "osm.import.source_missing"

// PhaseReporter is the progress part of ProgressReporter. Functions that
// return their outcome as an error take it instead of a ProgressReporter.
type PhaseReporter interface {
	SetPhase(phase string)
	SetProgress(current int64)
	SetTotal(total int64)
}

// PipelineError is a pipeline failure with its structured code (the codes
// reportPipelineFailure sends, e.g. "osm.import.osm2pgsql_failed") and
// parameters.
type PipelineError struct {
	Code   string
	Params map[string]any
	// Message is the legacy free-text message.
	Message string
	Err     error
}

func (e *PipelineError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Code + ": " + e.Err.Error()
	}
	return e.Code
}

func (e *PipelineError) Unwrap() error { return e.Err }

// capturingReporter adapts a PhaseReporter to ProgressReporter and records
// the failure instead of reporting it.
type capturingReporter struct {
	PhaseReporter
	failed  bool
	code    string
	params  map[string]any
	message string
}

func (r *capturingReporter) Fail(msg string) { r.failed = true; r.message = msg }
func (r *capturingReporter) Complete()       {}
func (r *capturingReporter) SetMessageCode(code string, params map[string]any) {
	r.code = code
	r.params = params
}

func (r *capturingReporter) err(ctx context.Context) error {
	if !r.failed {
		return nil
	}
	pe := &PipelineError{Code: r.code, Params: r.params, Message: r.message}
	if ctx.Err() != nil {
		pe.Err = context.Cause(ctx)
	}
	return pe
}

// RunPerRegionErr runs RunPerRegion and returns its outcome: nil on success,
// a *PipelineError on failure. When ctx was cancelled, the error also wraps
// the context's cause, so errors.Is(err, context.Canceled) and the stop
// causes of the scheduler work. It never calls Complete or Fail.
func (p *Pipeline) RunPerRegionErr(ctx context.Context, reg Region, config PipelineConfig, reporter PhaseReporter) error {
	cr := &capturingReporter{PhaseReporter: reporter}
	if ok := p.RunPerRegion(ctx, reg, config, cr); ok {
		return nil
	}
	if err := cr.err(ctx); err != nil {
		return err
	}
	return &PipelineError{Code: "osm.import.failed", Message: "osm import failed"}
}

// ProgressReporter abstracts job tracking from pipeline logic.
type ProgressReporter interface {
	SetPhase(phase string)
	SetProgress(current int64)
	SetTotal(total int64)
	Fail(errMsg string)
	Complete()
}

type structuredProgressReporter interface {
	SetMessageCode(code string, params map[string]any)
}

func reportPipelineFailure(reporter ProgressReporter, code string, params map[string]any, legacyMessage string) {
	if structured, ok := reporter.(structuredProgressReporter); ok {
		structured.SetMessageCode(code, params)
	}
	reporter.Fail(legacyMessage)
}

// RunPerRegion imports a single region via staging schema. This is the preferred
// import method — it supports per-region add/remove/update without affecting other regions.
//
// Concurrency: An advisory lock prevents concurrent imports of the SAME region.
// Parallel imports of DIFFERENT regions are allowed but may experience row-level
// lock waits on border ways (shared osm_ids). For sequential behavior, callers
// should serialize region imports (the geodata job slot does).
//
// Flow:
//  1. Download or reuse the source PBF, then preprocess it.
//  2. Mark the region as importing and import into a staging schema.
//  3. Atomically replace region data and import metadata, retrying after repair.
//  4. Analyze tables, validate geometries, refresh the boundary index and
//     free the space of replaced rows.
//  5. Release staging, temporary files and the advisory lock on return.
func (p *Pipeline) RunPerRegion(ctx context.Context, reg Region, config PipelineConfig,
	reporter ProgressReporter) bool {

	ctx = dbaccount.System(ctx, dbaccount.Maps)
	structure := dbaccount.MapStructure(ctx)
	regionID := reg.ID

	// A session lock keeps two imports of the same region apart. Its key is
	// an FNV-1a hash of the region ID.
	lock, err := dbutil.TrySessionLock(structure, p.Pool, regionImportLockKey(regionID), "osm region import "+regionID)
	switch {
	case errors.Is(err, dbutil.ErrSessionLockNoConnection):
		reportPipelineFailure(reporter, "osm.import.lock_connection_unavailable", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lock-Connection nicht verfügbar: "+err.Error())
		return false
	case err != nil:
		slog.Error("osm import: advisory lock query failed", "region", regionID, "error", err)
		reportPipelineFailure(reporter, "osm.import.advisory_lock_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Advisory Lock fehlgeschlagen: "+err.Error())
		return false
	case lock == nil:
		slog.Warn("osm import: region already being imported", "region", regionID)
		reportPipelineFailure(reporter, "osm.import.region_already_running", map[string]any{
			"region_id": regionID,
		}, "Region wird bereits importiert")
		return false
	}
	defer lock.Unlock()

	if err := os.MkdirAll(p.DataDir, 0755); err != nil {
		slog.Error("osm import: failed to create data dir", "error", err)
		reportPipelineFailure(reporter, "osm.import.data_dir_create_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Datenverzeichnis konnte nicht erstellt werden: "+err.Error())
		return false
	}

	// Write the Lua script to a temporary file.
	luaTmp, err := os.CreateTemp("", "skadia-osm-*.lua")
	if err != nil {
		slog.Error("osm import: failed to write lua tmp", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	defer os.Remove(luaTmp.Name())
	if !writePipelineLuaScript(luaTmp, regionID, reporter) {
		return false
	}

	pbfPath, ok := p.prepareRegionSource(ctx, reg, config, reporter)
	if !ok {
		return false
	}

	// === Phase 1.5: osmium tags-filter ===
	filteredPBF, cleanupPreprocess, osmErr := OsmiumPreprocess(ctx, p.DataDir, []string{pbfPath}, reporter)
	defer cleanupPreprocess()
	if osmErr != nil {
		slog.Error("osm import: osmium preprocessing failed", "error", osmErr)
		reportPipelineFailure(reporter, "osm.import.osmium_preprocess_failed", map[string]any{
			"region_id": regionID,
			"error":     osmErr.Error(),
		}, "osmium Preprocessing fehlgeschlagen: "+osmErr.Error())
		return false
	}
	importPBF := pbfPath
	if filteredPBF != "" {
		importPBF = filteredPBF
	}

	// Mark region as 'importing' (crash recovery: next start detects incomplete imports)
	_, _ = p.Pool.Exec(ctx, `
		INSERT INTO osm_import_regions (region_id, label, continent, categories, status)
		VALUES ($1, $2, $3, $4, 'importing')
		ON CONFLICT (region_id) DO UPDATE SET status = 'importing', imported_at = now()`,
		reg.ID, reg.Label, reg.Continent, config.Categories)

	// === Phase 2: Create staging schema + osm2pgsql import ===
	// NOTE: ClearRegionData is deferred to the atomic clear+merge transaction
	// to prevent data loss if the process crashes between clear and merge.
	// [C3] Unique schema name per region prevents race conditions
	stagingSchema, schemaErr := StagingSchema(regionID)
	// [I5] Validate schema name
	if schemaErr != nil {
		reportPipelineFailure(reporter, "osm.import.invalid_staging_schema", map[string]any{
			"region_id":      regionID,
			"staging_schema": stagingSchema,
		}, fmt.Sprintf("Ungültiger Staging-Schema-Name: %q", stagingSchema))
		return false
	}

	reporter.SetPhase("import")
	reporter.SetProgress(0)
	reporter.SetTotal(0)

	if !p.prepareStaging(ctx, regionID, stagingSchema, reporter) {
		return false
	}
	defer func() {
		_ = p.DropStagingSchema(context.Background(), regionID)
	}()

	importStart, ok := p.runStagingImport(ctx, regionID, config, stagingSchema, importPBF, luaTmp.Name(), reporter)
	if !ok {
		return false
	}

	// Enrichment columns already exist in public.osm_ways.
	// ImportRegionFromStaging copies only columns defined by the Lua script.

	published, ok := p.mergeStagingRegion(structure, lock.Conn(), regionID, stagingSchema, pbfPath, config, importStart, reporter)
	if !ok {
		return false
	}

	durationS := int(time.Since(importStart).Seconds())

	if published {
		p.refreshCountryBoundaryIndex(ctx, regionID)
	} else {
		p.finalizeRegionImport(ctx, regionID, reporter)
	}
	reporter.SetProgress(importTotal())

	// NOTE: reporter.Complete() is NOT called here — the caller manages job completion
	// because multiple regions share one reporter in sequential mode.
	slog.Info("osm import: per-region import completed", "region", regionID,
		"duration_s", durationS)
	return true
}

// writePipelineLuaScript writes and closes the script before the import starts.
func writePipelineLuaScript(luaTmp io.WriteCloser, regionID string, reporter ProgressReporter) bool {
	_, writeErr := luaTmp.Write(LuaScript)
	closeErr := luaTmp.Close()
	if err := writeErr; err != nil {
		slog.Error("osm import: failed to write lua content", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	if err := closeErr; err != nil {
		slog.Error("osm import: failed to close lua tmp", "error", err)
		reportPipelineFailure(reporter, "osm.import.lua_write_failed", map[string]any{
			"region_id": regionID,
			"error":     err.Error(),
		}, "Lua-Script konnte nicht geschrieben werden: "+err.Error())
		return false
	}
	return true
}

// prepareStaging is called under the region lock, both after an interrupted
// worker and before retrying a failed in-memory import. A failed reset must
// never allow the merge to see a previous attempt's rows.
func (p *Pipeline) prepareStaging(ctx context.Context, regionID, schema string, reporter ProgressReporter) bool {
	ctx = dbaccount.MapStructure(ctx)
	err := p.DropStagingSchema(ctx, regionID)
	if err == nil {
		_, err = p.Pool.Exec(ctx, "CREATE SCHEMA "+schema)
	}
	if err == nil {
		return true
	}
	reportPipelineFailure(reporter, "osm.import.staging_schema_create_failed", map[string]any{
		"region_id": regionID, "staging_schema": schema, "error": err.Error(),
	}, "Staging-Schema konnte nicht erstellt werden: "+err.Error())
	return false
}
