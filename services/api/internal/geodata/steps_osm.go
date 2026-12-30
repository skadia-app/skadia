package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Failure codes of the steps (last_error.code) besides the pipeline's own
// dotted codes, which pass through unchanged (osm.import.*, osm.enrichment.*)
// except osm.CodeSourceMissing, which becomes CodeSourceMissing.
const (
	CodeStepUnavailable    = "step_unavailable"            // this process lacks what the step needs (profile without the feature)
	CodeVolumeMissing      = "volume_not_configured"       // the data directory of the step is not configured
	CodeSourceNotInCatalog = "source_not_in_catalog"       // the area names a source without a geo_sources row
	CodeSourceFetchFailed  = "source_fetch_failed"         // download or patch of a source file failed
	CodeCellsFailed        = "cells_failed"                // cells of a grid step failed (the others are recorded)
	CodeCoverageFailed     = "coverage_build_failed"       // the coverage build failed
	CodeCoverageNotLoaded  = "coverage_not_loaded"         // routing tiles refused: no coverage grids loaded
	CodeRoutingTilesFailed = "routing_tiles_failed"        // the routing tile build failed
	CodeRebuildInProgress  = "routing_rebuild_in_progress" // another tile build runs in this process
	CodeOSMRemoveFailed    = "osm_remove_failed"           // removing the area's map data failed
	// CodeCategoriesUnknown: the area's stored category list names no
	// category this version knows. Importing it would import every
	// category, so the area waits for an admin to choose categories.
	CodeCategoriesUnknown = "categories_unknown"
)

// OSMPipeline is the OSM import pipeline the steps drive. *osm.Pipeline
// implements it.
type OSMPipeline interface {
	RunPerRegionErr(ctx context.Context, reg osm.Region, config osm.PipelineConfig, reporter osm.PhaseReporter) error
	RunEnrichmentAndSplittingErr(ctx context.Context, regionFilter string, opts osm.EnrichmentOptions, reporter osm.PhaseReporter) error
	// ClearRegionData removes the region's rows for the job applying it.
	ClearRegionData(ctx context.Context, regionID, jobID string) error
	// DropStagingSchema drops the staging schema a killed import of the
	// region left behind.
	DropStagingSchema(ctx context.Context, regionID string) error
	// DropStagingSchemas drops every staging schema (no import runs) and
	// returns their names.
	DropStagingSchemas(ctx context.Context) ([]string, error)
}

var _ OSMPipeline = (*osm.Pipeline)(nil)

// SourceFetcher downloads and patches source files. HTTPSourceFetcher is the
// production implementation.
type SourceFetcher interface {
	// Download downloads a source file into its part file and renames it
	// when complete (osm.DownloadSource).
	Download(ctx context.Context, d osm.SourceDownload) (osm.SourceDownloadResult, error)
	// Patch applies the replication diffs after lastSeq (osm.PatchPBFFrom);
	// osm.ErrTooOld when the gap is too large.
	Patch(ctx context.Context, pbfPath, replicationURL string, lastSeq int) (osm.PatchResult, error)
	// Allowed reports whether a URL taken from a file header may be used.
	Allowed(rawURL string) bool
}

// HTTPSourceFetcher fetches source files through one download client
// (osm.NewDownloadClient: catalogue hosts only).
type HTTPSourceFetcher struct{ Client *httpfetch.Client }

// Download implements SourceFetcher.
func (f HTTPSourceFetcher) Download(ctx context.Context, d osm.SourceDownload) (osm.SourceDownloadResult, error) {
	return osm.DownloadSource(ctx, f.Client, d)
}

// Patch implements SourceFetcher.
func (f HTTPSourceFetcher) Patch(ctx context.Context, pbfPath, replicationURL string, lastSeq int) (osm.PatchResult, error) {
	return osm.PatchPBFFrom(ctx, f.Client, pbfPath, replicationURL, lastSeq)
}

// Allowed implements SourceFetcher.
func (f HTTPSourceFetcher) Allowed(rawURL string) bool { return f.Client.Allowed(rawURL) }

// CoverageHandle is the process's coverage reader handle; the coverage step
// re-opens it after a build and the routing step refuses to build without
// it. *coverage.Reloadable implements it.
type CoverageHandle interface {
	Reload() (bool, error)
	Loaded() bool
}

var _ CoverageHandle = (*coverage.Reloadable)(nil)

// TileBuilder builds routing tiles. *routing.GraphManager implements it; its
// rebuild ends with a reload of this process's tile reader.
type TileBuilder interface {
	RebuildTilesOpts(ctx context.Context, pool *pgxpool.Pool, opts routing.RebuildOptions) error
}

var _ TileBuilder = (*routing.GraphManager)(nil)

// Default figures of the build steps.
const (
	defaultTileCacheBytes  = 1_000_000_000
	defaultTileWorkers     = 2
	defaultCoverageWorkers = 4
	// dbSampleInterval is how often the import samples the database size
	// for its peak (pg_database_size is cheap). At 30 s a measured import
	// reported a peak about 15 % below the one a 10 s sampler saw.
	dbSampleInterval = 10 * time.Second
)

// StepsConfig wires the real steps of applying an area. DB and Dirs are
// required; a step whose dependency is nil fails with CodeStepUnavailable
// (an instance whose profile lacks the feature never gets the run, because
// the run claims only workers that mount the areas' volumes).
type StepsConfig struct {
	// DB is the pool the steps record their rows with (the reconciler's DB).
	DB DB
	// Dirs are the data directories (DirsFromVolumes of the task volumes).
	Dirs Dirs
	// Pool is handed to the coverage and routing tile builders.
	Pool *pgxpool.Pool

	// Pipeline imports, enriches and removes OSM data.
	Pipeline OSMPipeline
	// Sources downloads and patches source files.
	Sources SourceFetcher
	// DEMClient and SegmentClient are the download clients of the grid
	// downloaders; nil: a client limited to the downloader's own host.
	DEMClient     *httpfetch.Client
	SegmentClient *httpfetch.Client
	// Segments configures step 5: download or local build (steps_segments.go).
	Segments SegmentStepConfig
	// Coverage is the coverage reader handle (step 6 reloads it, step 7
	// requires it to be loaded).
	Coverage CoverageHandle
	// Tiles builds routing tiles.
	Tiles TileBuilder

	// Reload runs the reload hooks of one kind on this process
	// (Reloader.Reload); nil: none. Failures are logged, they do not fail the
	// step: the data on disk is complete, and every instance reloads again
	// when it sees the new geodata version.
	Reload func(ctx context.Context, kind ReloadKind) error
	// OSMRemoved is called after an area's map data was removed (the
	// country boundary index drops the rows of deleted boundaries); nil:
	// nothing.
	OSMRemoved func()
	// RefreshCountryIndex indexes the country boundaries of one import
	// region after a rectangle got its country shapes; nil with a Pool:
	// osm.RefreshCountryBoundaryIndexForRegion on the Pool, nil without one:
	// none (lookups index missing rows in the background).
	RefreshCountryIndex func(ctx context.Context, region string) error
	// DatabaseSize returns the size of the database (DatabaseSizeFunc); nil:
	// the import records no database figures.
	DatabaseSize func(ctx context.Context) (int64, error)

	// TileCacheBytes, TileWorkers and CoverageWorkers tune the builders;
	// zero takes the defaults.
	TileCacheBytes  int64
	TileWorkers     int
	CoverageWorkers int

	// Test seams; nil takes the real functions.
	DownloadDEM      func(ctx context.Context, cfg dem.DEMSourceConfig, cells []dem.HGTCell, progress func(done, total int64)) ([]dem.CellResult, error)
	DownloadSegments func(ctx context.Context, tiles []string, outputDir string, opts osm.SegmentDownloadOptions) ([]osm.SegmentOutcome, error)
	BuildCoverage    func(ctx context.Context, opts coverage.BuildCoverageOptions, progress func(done, total int64)) error
}

// DatabaseSizeFunc returns a StepsConfig.DatabaseSize reading the size of
// the current database through q.
func DatabaseSizeFunc(q Querier) func(ctx context.Context) (int64, error) {
	return func(ctx context.Context) (int64, error) {
		var n int64
		err := q.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
		return n, err
	}
}

// steps holds the configuration of the real steps.
type steps struct{ cfg StepsConfig }

// Steps are the real steps of applying an area: a StepSet of ApplySteps and
// RemovalSteps that also clears up after killed runs (RunPreparer).
type Steps struct {
	StepSet
	s *steps
}

var _ RunPreparer = (*Steps)(nil)

// PrepareRun implements RunPreparer: it drops the staging schemas of killed
// imports and removes the temporary files killed steps left on the
// volumes. Failures are logged; the run goes on.
func (x *Steps) PrepareRun(ctx context.Context, started time.Time) {
	x.s.prepareRun(ctx, started)
}

// NewSteps returns the real steps of applying an area (ApplySteps and
// RemovalSteps) for NewReconcileConfig.
func NewSteps(cfg StepsConfig) *Steps {
	if cfg.TileCacheBytes <= 0 {
		cfg.TileCacheBytes = defaultTileCacheBytes
	}
	if cfg.TileWorkers <= 0 {
		cfg.TileWorkers = defaultTileWorkers
	}
	if cfg.CoverageWorkers <= 0 {
		cfg.CoverageWorkers = defaultCoverageWorkers
	}
	if cfg.DownloadDEM == nil {
		cfg.DownloadDEM = dem.DownloadCells
	}
	if cfg.DownloadSegments == nil {
		cfg.DownloadSegments = osm.DownloadSegments
	}
	if cfg.BuildCoverage == nil {
		pool := cfg.Pool
		cfg.BuildCoverage = func(ctx context.Context, opts coverage.BuildCoverageOptions, progress func(done, total int64)) error {
			if pool == nil {
				return errors.New("coverage build: no database pool")
			}
			return coverage.RunBuildCoverage(ctx, pool, opts, progress)
		}
	}
	if cfg.RefreshCountryIndex == nil && cfg.Pool != nil {
		pool := cfg.Pool
		cfg.RefreshCountryIndex = func(ctx context.Context, region string) error {
			_, err := osm.RefreshCountryBoundaryIndexForRegion(ctx, pool, region)
			return err
		}
	}
	s := &steps{cfg: cfg}
	return &Steps{s: s, StepSet: StepSet{
		StepSourceFetch:     s.sourceFetch,
		StepOSMExtract:      s.osmExtract,
		StepOSMImport:       s.osmImport,
		StepOSMEnrich:       s.osmEnrich,
		StepDEMDownload:     s.demDownload,
		StepBRouterSegments: s.brouterSegments,
		StepCoverageBuild:   s.coverageBuild,
		StepRoutingTiles:    s.routingTiles,
		StepOSMRemove:       s.osmRemove,
		StepSourceRemove:    s.sourceRemove,
	}}
}

// ---------------------------------------------------------------------------
// Helpers shared by the steps
// ---------------------------------------------------------------------------

// recordContext returns a context for writing a step's results that is not
// cancelled with the run: what a step completed is recorded also when the run
// is being stopped.
func recordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
}

// stopped returns the error a step returns when its context ended.
func stopped(ctx context.Context) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return ctx.Err()
}

func unavailable(step StepID, what string) error {
	return &StepError{Code: CodeStepUnavailable, Params: map[string]any{"step": string(step), "missing": what},
		Message: fmt.Sprintf("%s: %s not available on this instance", step, what)}
}

func volumeMissing(volume string) error {
	return &StepError{Code: CodeVolumeMissing, Params: map[string]any{"volume": volume},
		Message: "data directory of volume " + volume + " not configured"}
}

// reload runs the reload hooks of kind on this process; a failure is logged.
func (s *steps) reload(ctx context.Context, kind ReloadKind) {
	if s.cfg.Reload == nil {
		return
	}
	if err := s.cfg.Reload(ctx, kind); err != nil {
		slog.Warn("geodata: reload after step failed", "kind", kind, "error", err)
	}
}

// stepProgress forwards a step's progress to the run's reporter. The total is
// written only when it changes (each write is a database update); pipeline
// phases are not forwarded, the run's phase stays the step.
type stepProgress struct {
	rep   tasks.Reporter
	mu    sync.Mutex
	total int64
	set   bool
}

func newStepProgress(rep tasks.Reporter) *stepProgress {
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	return &stepProgress{rep: rep}
}

func (p *stepProgress) SetPhase(string) {}

func (p *stepProgress) SetTotal(total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.set && p.total == total {
		return
	}
	p.total, p.set = total, true
	p.rep.SetTotal(total)
}

func (p *stepProgress) SetProgress(done int64) { p.rep.SetProgress(done) }

func (p *stepProgress) report(done, total int64) {
	p.SetTotal(total)
	p.SetProgress(done)
}

var _ osm.PhaseReporter = (*stepProgress)(nil)

// pipelineStepError converts a pipeline failure into the area's code space:
// the pipeline's dotted codes pass through, its source-missing code becomes
// CodeSourceMissing. Other errors are returned as they are (the reconciler
// records them as CodeStepFailed).
func pipelineStepError(err error) error {
	pe, ok := errors.AsType[*osm.PipelineError](err)
	if !ok {
		return err
	}
	code := pe.Code
	switch code {
	case osm.CodeSourceMissing:
		code = CodeSourceMissing
	case "":
		code = CodeStepFailed
	}
	return &StepError{Code: code, Params: pe.Params, Message: pe.Message, Err: err}
}

// ---------------------------------------------------------------------------
// Step 1: source_fetch
// ---------------------------------------------------------------------------

// sourceFetch brings every source of the area onto disk: a source that is
// not present (or a redownload op) is downloaded into its part file,
// continued when a part with a stored validator exists; a refresh patches a
// present source with the stored replication URL and sequence. A source too
// old to patch is downloaded when redownload_if_too_old is captured,
// otherwise the area fails with source_too_old. A download or patch due for
// a source no longer offered upstream fails with source_gone and keeps the
// file. The step writes the geo_sources rows itself.
func (s *steps) sourceFetch(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if !a.HasFeature(FeatureOSMData) {
		return StepResult{NoWork: true}, nil
	}
	if s.cfg.Sources == nil {
		return StepResult{}, unavailable(StepSourceFetch, "source downloads")
	}
	srcs, err := ListSources(ctx, s.cfg.DB, a.SourceIDs)
	if err != nil {
		return StepResult{}, err
	}
	prog := newStepProgress(in.Reporter)
	var res StepResult
	acted := false
	// kinds collects how each source was handled; "" for one recorded from
	// disk or left as it was (StepStats.Fetch).
	kinds := map[string]bool{}
	for _, id := range a.SourceIDs {
		i := slices.IndexFunc(srcs, func(x Source) bool { return x.ID == id })
		if i < 0 {
			return res, &StepError{Code: CodeSourceNotInCatalog, Params: map[string]any{"source": id},
				Message: "no source record for " + id}
		}
		src := srcs[i]
		if s.cfg.Dirs.OSM == "" {
			return res, volumeMissing(tasks.VolumeOSM)
		}
		path, err := s.cfg.Dirs.SourcePath(id)
		if err != nil {
			return res, err
		}
		oldSize, _, exists, err := statFile(path)
		if err != nil {
			return res, fmt.Errorf("source file of %s: %w", id, err)
		}
		present := exists && src.State == SourcePresent
		if exists && !present && !in.Work.HasOp(OpRedownload) {
			// A file under the final name is complete (a download renames
			// its part file into place, a patch its output), but a run killed
			// before recording it left the row behind. Record the file
			// instead of downloading it again from the first byte.
			hdr, herr := osm.ReadPBFHeader(path)
			if herr == nil {
				if err := s.recordPresent(ctx, src, oldSize, hdr); err != nil {
					return res, err
				}
				slog.Info("geodata: source file found complete on disk, recorded", "source", id, "bytes", oldSize)
				// Nothing on disk changed now: no version bump for it.
				acted = true
				kinds[""] = true
				res.Stats.SourceBytes += oldSize
				continue
			}
			slog.Warn("geodata: source file on disk is not readable, downloading it again", "source", id, "error", herr)
		}
		download := !present || in.Work.HasOp(OpRedownload)
		if (download || in.Work.RefreshAt != nil) && sourceGone(id) {
			// The entry no longer exists upstream: its URLs lead nowhere.
			// Keep the file on disk and let an admin decide.
			return res, &StepError{Code: CodeSourceGone, Params: map[string]any{"area": a.ID, "source": id},
				Message: "source " + id + " no longer exists upstream; recreate the area from other sources"}
		}
		var size int64
		switch {
		case download:
			kinds[FetchDownload] = true
			size, err = s.download(ctx, src, path, prog)
		case in.Work.RefreshAt != nil:
			kinds[FetchPatch] = true
			size, err = s.patch(ctx, in, src, path, prog)
		default:
			kinds[""] = true
			res.Stats.SourceBytes += oldSize
			continue
		}
		if err != nil {
			return res, err
		}
		acted = true
		res.Wrote = true
		res.Stats.SourceBytes += size
		if size > oldSize || !exists {
			if res.Stats.VolumeBytes == nil {
				res.Stats.VolumeBytes = map[string]int64{}
			}
			added := size
			if exists {
				added = size - oldSize
			}
			res.Stats.VolumeBytes[tasks.VolumeOSM] += added
		}
	}
	if !acted {
		return StepResult{NoWork: true}, nil
	}
	if len(kinds) == 1 {
		for k := range kinds {
			res.Stats.Fetch = k
		}
	}
	return res, nil
}

// sourceGone reports whether the catalogue marks the source as no longer
// existing upstream (source_missing).
func sourceGone(id string) bool {
	r, ok := osm.RegionByID(id)
	return ok && r.SourceMissing
}

// download fetches one source file and records it as present. It returns
// the size of the complete file.
func (s *steps) download(ctx context.Context, src Source, path string, prog *stepProgress) (int64, error) {
	validator := ""
	if src.DownloadValidator != nil {
		if _, err := os.Stat(osm.PartPath(path)); err == nil {
			validator = *src.DownloadValidator
		}
	}
	slog.Info("geodata: downloading source", "source", src.ID, "continue", validator != "")
	r, err := s.cfg.Sources.Download(ctx, osm.SourceDownload{
		URL: src.PBFURL, Path: path, Validator: validator,
		StoreValidator: func(v string) error {
			rctx, cancel := recordContext(ctx)
			defer cancel()
			return s.storeValidator(rctx, src.ID, v)
		},
		Progress: prog.report,
	})
	if err != nil {
		if ctx.Err() != nil {
			return 0, stopped(ctx)
		}
		return 0, s.sourceFailed(ctx, src, path, "download", err)
	}
	if err := s.recordPresent(ctx, src, r.Size, r.Header); err != nil {
		return 0, err
	}
	slog.Info("geodata: source downloaded", "source", src.ID, "bytes", r.Size, "resumed", r.Resumed, "sequence", r.Header.Sequence)
	return r.Size, nil
}

// recordPresent records a complete source file of size bytes as present,
// with the replication fields of its header; the replication URL of a
// catalogue source is the catalogue's. A header without sequence or
// timestamp leaves them empty: the next refresh then cannot patch the file
// and the area waits with source_too_old, so the gap is logged here.
func (s *steps) recordPresent(ctx context.Context, src Source, size int64, hdr osm.PBFHeader) error {
	var (
		seq  *int64
		ts   *time.Time
		repl = src.ReplicationURL
	)
	if hdr.Sequence > 0 {
		n := int64(hdr.Sequence)
		seq = &n
	}
	if !hdr.Timestamp.IsZero() {
		t := hdr.Timestamp.UTC()
		ts = &t
	}
	if seq == nil || ts == nil {
		slog.Warn("geodata: source file header lacks replication fields, later updates need a new download",
			"source", src.ID, "has_sequence", seq != nil, "has_timestamp", ts != nil)
	}
	if r, ok := osm.RegionByID(src.ID); ok && r.UpdatesURL != "" {
		// The catalogue's updates URL wins over the header's: the run start
		// (RefreshSourceURLs) sets it, and a header of the old path scheme
		// would otherwise flip it back with every download.
		u := r.UpdatesURL
		repl = &u
	} else if u := hdr.ReplicationURL; u != "" {
		if s.cfg.Sources.Allowed(u) {
			repl = &u
		} else {
			slog.Warn("geodata: replication URL of the file header refused", "source", src.ID, "url", u)
		}
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if _, err := s.cfg.DB.Exec(rctx, `
		UPDATE geo_sources
		   SET state = 'present', size_bytes = $2, size_checked_at = now(), sequence = $3, source_timestamp = $4,
		       replication_url = $5, fetched_at = now(), download_validator = NULL, error = NULL, updated_at = now()
		 WHERE id = $1`, src.ID, size, seq, ts, repl); err != nil {
		return fmt.Errorf("record source %s: %w", src.ID, err)
	}
	return nil
}

// patch applies the replication diffs to a present source. A source too old
// to patch (or without replication information) is downloaded again when
// the work allows it; otherwise the area fails with source_too_old.
func (s *steps) patch(ctx context.Context, in StepInput, src Source, path string, prog *stepProgress) (int64, error) {
	tooOld := func() (int64, error) {
		if in.Work.HasOp(OpRedownloadIfTooOld) {
			return s.download(ctx, src, path, prog)
		}
		params := map[string]any{"source": src.ID}
		if src.SizeBytes != nil {
			params["download_bytes"] = *src.SizeBytes
		}
		return 0, &StepError{Code: CodeSourceTooOld, Params: params,
			Message: "source " + src.ID + " is too old for an update; it must be downloaded again"}
	}
	if src.ReplicationURL == nil || *src.ReplicationURL == "" || src.Sequence == nil {
		// Without the stored state the diffs cannot be chosen: like a source
		// too old to patch, it needs a new download.
		slog.Warn("geodata: source without replication state, cannot be patched", "source", src.ID)
		return tooOld()
	}
	r, err := s.cfg.Sources.Patch(ctx, path, *src.ReplicationURL, int(*src.Sequence))
	if errors.Is(err, osm.ErrTooOld) {
		return tooOld()
	}
	if err != nil {
		if ctx.Err() != nil {
			return 0, stopped(ctx)
		}
		return 0, s.sourceFailed(ctx, src, path, "patch", err)
	}
	size, _, _, err := statFile(path)
	if err != nil {
		return 0, fmt.Errorf("source file of %s: %w", src.ID, err)
	}
	seq := int64(r.Sequence)
	ts := src.SourceTimestamp
	if !r.Timestamp.IsZero() {
		t := r.Timestamp.UTC()
		ts = &t
	} else if r.Patched {
		ts = nil
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if _, err := s.cfg.DB.Exec(rctx, `
		UPDATE geo_sources
		   SET state = 'present', size_bytes = $2, size_checked_at = now(), sequence = $3, source_timestamp = $4,
		       patched_at = now(), error = NULL, updated_at = now()
		 WHERE id = $1`, src.ID, size, seq, ts); err != nil {
		return 0, fmt.Errorf("record source %s: %w", src.ID, err)
	}
	slog.Info("geodata: source patched", "source", src.ID, "sequence", seq, "diffs", r.Diffs)
	return size, nil
}

// storeValidator stores (or clears, for "") the validator of a download in
// progress.
func (s *steps) storeValidator(ctx context.Context, id, v string) error {
	var arg *string
	if v != "" {
		arg = &v
	}
	if _, err := s.cfg.DB.Exec(ctx, `UPDATE geo_sources SET download_validator = $2, updated_at = now() WHERE id = $1`, id, arg); err != nil {
		return fmt.Errorf("store download validator of %s: %w", id, err)
	}
	return nil
}

// sourceFailed records a failed download or patch on the source row (state
// failed when no file is on disk) and returns the step error.
func (s *steps) sourceFailed(ctx context.Context, src Source, path, action string, err error) error {
	now := time.Now().UTC()
	info := ErrorInfo{Code: CodeSourceFetchFailed, Params: map[string]any{"source": src.ID, "action": action},
		Message: err.Error(), At: &now}
	raw, merr := marshalJSON(info, "null")
	if merr == nil {
		_, exists, _ := fileExists(path)
		rctx, cancel := recordContext(ctx)
		defer cancel()
		if _, xerr := s.cfg.DB.Exec(rctx, `
			UPDATE geo_sources SET error = $2::jsonb, state = CASE WHEN $3 THEN state ELSE 'failed' END, updated_at = now()
			 WHERE id = $1`, src.ID, raw, exists); xerr != nil {
			slog.Warn("geodata: recording the source failure failed", "source", src.ID, "error", xerr)
		}
	}
	return &StepError{Code: CodeSourceFetchFailed, Params: info.Params, Message: info.Message, Err: err}
}

func fileExists(path string) (int64, bool, error) {
	size, _, ok, err := statFile(path)
	return size, ok, err
}

// ---------------------------------------------------------------------------
// Step 2: osm_import
// ---------------------------------------------------------------------------

// importRegion returns the pipeline region of an area: the catalogue entry of
// a catalogue area, else one built from the area (the import reads only the
// local source file).
func importRegion(a Area) osm.Region {
	if a.Kind == AreaKindCatalog {
		if r, ok := osm.RegionByID(a.ID); ok {
			return r
		}
	}
	r := osm.Region{ID: a.ID, Label: a.Label, MinLon: a.BBox.MinLon, MinLat: a.BBox.MinLat, MaxLon: a.BBox.MaxLon, MaxLat: a.BBox.MaxLat}
	if a.Kind == AreaKindBBox {
		r.Continent = customContinent
	}
	return r
}

// importFileID is the id of the file osm_import of a reads under
// Dirs.SourcePath: a catalogue area's one source, a rectangle's extract (the
// file under its own id). Only for an area that passed sourcesInvalid.
func importFileID(a Area) string {
	if a.Kind == AreaKindBBox || len(a.SourceIDs) == 0 {
		return a.ID
	}
	return a.SourceIDs[0]
}

// customContinent is the continent a rectangle area is recorded under in
// osm_import_regions.
const customContinent = "custom"

// osmImport imports the area's local source file with its effective
// categories (never downloads, no disk check of its own: the run checked the
// plan). A rectangle imports its extract (built again first when it is
// missing or older than a source), drops its point rows far outside the
// rectangle (trimRectanglePoints) and then gets the country shapes its
// sources lack. An import that produced no rows succeeds with NoData.
func (s *steps) osmImport(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if s.cfg.Pipeline == nil {
		return StepResult{}, unavailable(StepOSMImport, "OSM pipeline")
	}
	if len(a.Categories) > 0 && len(a.EffectiveCategories()) == 0 {
		// An explicit selection whose ids this version does not know
		// expands to nothing, and the import reads an empty list as "all".
		return StepResult{}, &StepError{Code: CodeCategoriesUnknown,
			Message: fmt.Sprintf("area %s selects no category this version knows: %v", a.ID, a.Categories)}
	}
	if err := sourcesInvalid(a); err != nil {
		return StepResult{}, err
	}
	if s.cfg.Dirs.OSM == "" {
		return StepResult{}, volumeMissing(tasks.VolumeOSM)
	}
	path, err := s.cfg.Dirs.SourcePath(importFileID(a))
	if err != nil {
		return StepResult{}, err
	}
	prog := newStepProgress(in.Reporter)
	if a.Kind == AreaKindBBox {
		if err := s.ensureExtract(ctx, a, path, prog); err != nil {
			return StepResult{}, err
		}
	}
	sourceBytes, _, _ := fileExists(path)
	filteredPath := osm.FilteredPath(path)
	filteredBefore, _, _ := fileExists(filteredPath)

	before := s.databaseSize(ctx)
	stopSampling := s.sampleDatabasePeak(ctx)
	reg := importRegion(a)
	if a.Kind == AreaKindBBox {
		reg.SizeMB = int((sourceBytes + 1<<20 - 1) >> 20)
	}
	err = s.cfg.Pipeline.RunPerRegionErr(ctx, reg, osm.PipelineConfig{
		JobID:      in.JobID,
		Categories: a.EffectiveCategories(), LocalPBFOnly: true, SkipDiskCheck: true, SourcePath: path,
		MemoryInterrupted: a.Import.Interrupted, RecordRead: in.RecordRead,
	}, prog)
	peak := stopSampling()
	if err != nil {
		if ctx.Err() != nil {
			return StepResult{}, stopped(ctx)
		}
		return StepResult{}, pipelineStepError(err)
	}

	// The pipeline replaced the area's rows: from here on the step changed
	// the OSM tables, also when it fails or is stopped.
	if a.Kind == AreaKindBBox {
		if err := trimRectanglePoints(ctx, s.cfg.DB, a); err != nil {
			if ctx.Err() != nil {
				return StepResult{Wrote: true, OSMChanged: true}, stopped(ctx)
			}
			return StepResult{Wrote: true, OSMChanged: true}, &StepError{Code: CodeStepFailed, Message: err.Error(), Err: err}
		}
	}

	res := StepResult{Wrote: true, OSMChanged: true, Stats: StepStats{SourceBytes: sourceBytes}}
	// The filtered copy stays on the osm volume for the next import.
	if filtered, ok, _ := fileExists(filteredPath); ok {
		res.Stats.FilteredBytes = filtered
		if filtered > filteredBefore {
			res.Stats.VolumeBytes = map[string]int64{tasks.VolumeOSM: filtered - filteredBefore}
		}
	}
	if before > 0 {
		after := s.databaseSize(ctx)
		if a.OSMGeneration == 0 && after > before {
			// The growth of a first import is the plan's figure; a reimport
			// replaces rows and says nothing about it.
			res.Stats.DBBytes = after - before
		}
		if peak = max(peak, after); peak > before {
			res.Stats.DBPeakBytes = peak - before
		}
	}
	tables, err := sourceRegionTables(ctx, s.cfg.DB)
	if err != nil {
		return res, err
	}
	hasRows, err := regionHasRows(ctx, s.cfg.DB, tables, a.ID)
	if err != nil {
		return res, err
	}
	res.NoData = !hasRows
	if a.Kind == AreaKindBBox {
		// The import replaced the area's rows, shapes included: add them
		// again.
		if err := s.countryShapes(ctx, a); err != nil {
			return res, err
		}
	}
	s.reload(ctx, ReloadOSM)
	return res, nil
}

// rectangleMargin is how far (degrees) beyond its rectangle a rectangle
// area keeps its point rows (trimRectanglePoints) and enriches ways
// (enrichmentOptions).
const rectangleMargin = 0.1

// trimRectanglePoints deletes the point rows of rectangle area a that lie
// outside its rectangle grown by rectangleMargin. The extract keeps whole
// the relations that touch the rectangle and the country boundary relations,
// and the import makes POIs of the tagged nodes on their ways (summits and
// passes on border ways, settlements, landmarks, barriers) up to more than
// 100 km away. Ways crossing the edge stay. osm_pois is the only table of
// the import with point rows; its rows belong to one area each
// (source_region), so another area's row of the same OSM object stays.
// Repeating it deletes nothing more.
func trimRectanglePoints(ctx context.Context, q Querier, a Area) error {
	tag, err := q.Exec(ctx, `
		DELETE FROM osm_pois
		 WHERE source_region = $1
		   AND NOT ST_Intersects(geom, ST_Expand(ST_MakeEnvelope($2, $3, $4, $5, 4326), $6))`,
		a.ID, a.BBox.MinLon, a.BBox.MinLat, a.BBox.MaxLon, a.BBox.MaxLat, rectangleMargin)
	if err != nil {
		return fmt.Errorf("points outside the rectangle of area %s: %w", a.ID, err)
	}
	if n := tag.RowsAffected(); n > 0 {
		slog.Info("geodata: points outside the rectangle removed", "area", a.ID, "rows", n)
	}
	return nil
}

// databaseSize returns the database size, 0 when unknown.
func (s *steps) databaseSize(ctx context.Context) int64 {
	if s.cfg.DatabaseSize == nil {
		return 0
	}
	n, err := s.cfg.DatabaseSize(ctx)
	if err != nil {
		slog.Debug("geodata: database size unknown", "error", err)
		return 0
	}
	return n
}

// sampleDatabasePeak samples the database size while an import runs; the
// returned function stops the sampling and returns the largest size seen (0
// without samples).
func (s *steps) sampleDatabasePeak(ctx context.Context) func() int64 {
	if s.cfg.DatabaseSize == nil {
		return func() int64 { return 0 }
	}
	return samplePeak(ctx, dbSampleInterval, s.databaseSize)
}

// samplePeak calls size every interval until the returned function is
// called, which returns the largest value seen (0 without samples).
func samplePeak(ctx context.Context, every time.Duration, size func(context.Context) int64) func() int64 {
	sctx, cancel := context.WithCancel(ctx)
	var (
		wg   sync.WaitGroup
		peak int64
	)
	wg.Go(func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-sctx.Done():
				return
			case <-t.C:
				if n := size(sctx); n > peak {
					peak = n
				}
			}
		}
	})
	return func() int64 {
		cancel()
		wg.Wait()
		return peak
	}
}

// ---------------------------------------------------------------------------
// Step 3: osm_enrich
// ---------------------------------------------------------------------------

// osmEnrich enriches the area's ways. It runs only when the effective
// categories contain ways and the area has ways; an empty extent is an error,
// never an enrichment of all ways. Either way the step succeeds and the area
// counts as enriched. Only an enrichment that ran reports OSMChanged; a failed
// or stopped one reports no change (the pass that completes it later does).
func (s *steps) osmEnrich(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if !osm.EnrichWays(a.EffectiveCategories()) {
		return StepResult{}, nil
	}
	var hasWays bool
	if err := s.cfg.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM osm_way_regions WHERE region_id = $1)`, a.ID).Scan(&hasWays); err != nil {
		return StepResult{}, fmt.Errorf("ways of area %s: %w", a.ID, err)
	}
	if !hasWays {
		return StepResult{}, nil
	}
	if s.cfg.Pipeline == nil {
		return StepResult{}, unavailable(StepOSMEnrich, "OSM pipeline")
	}
	// The byte basis is the file the import read: a rectangle's extract, a
	// catalogue area's one source (the plan estimates both from it).
	var sourceBytes int64
	if p, err := s.cfg.Dirs.SourcePath(importFileID(a)); err == nil {
		sourceBytes, _, _ = fileExists(p)
	}
	before := s.databaseSize(ctx)
	opts := enrichmentOptions(a)
	opts.JobID, opts.AreaID = in.JobID, a.ID
	err := s.cfg.Pipeline.RunEnrichmentAndSplittingErr(ctx, a.ID, opts, newStepProgress(in.Reporter))
	if err != nil {
		if ctx.Err() != nil {
			return StepResult{}, stopped(ctx)
		}
		return StepResult{}, pipelineStepError(err)
	}
	res := StepResult{Wrote: true, OSMChanged: true, Stats: StepStats{SourceBytes: sourceBytes}}
	// The growth of the first enrichment of an area is the plan's figure;
	// a later one rewrites the rows of a reimport and says nothing about it.
	if a.EnrichedGeneration == 0 && before > 0 {
		if after := s.databaseSize(ctx); after > before {
			res.Stats.DBBytes = after - before
		}
	}
	return res, nil
}

// enrichmentOptions returns the enrichment options of area a. A catalogue
// area enriches the expanded extent of its ways; a rectangle its rectangle
// grown by rectangleMargin, the margin its points keep: the extent of its
// ways would reach as far as the relations its extract keeps whole, and
// re-enrich other areas' ways there.
func enrichmentOptions(a Area) osm.EnrichmentOptions {
	opts := osm.EnrichmentOptions{NoGlobalFallback: true}
	if a.Kind == AreaKindBBox {
		m := rectangleMargin
		opts.Extent = &osm.ExtractBBox{MinLon: a.BBox.MinLon - m, MinLat: a.BBox.MinLat - m,
			MaxLon: a.BBox.MaxLon + m, MaxLat: a.BBox.MaxLat + m}
	}
	return opts
}

// ---------------------------------------------------------------------------
// Country shapes of rectangle areas
// ---------------------------------------------------------------------------

// countryShape is one country boundary a rectangle gets from the catalogue.
type countryShape struct {
	id      int64
	iso     string
	name    string
	polygon []byte
}

// regionCountry returns the country entry of a catalogue source: the source
// itself when it is a country, else its nearest ancestor of class country.
func regionCountry(id string) (osm.Region, bool) {
	for range 16 {
		r, ok := osm.RegionByID(id)
		if !ok {
			return osm.Region{}, false
		}
		if r.Class == osm.ClassCountry {
			return r, true
		}
		if r.Parent == "" {
			return osm.Region{}, false
		}
		id = r.Parent
	}
	return osm.Region{}, false
}

// countryShapes returns the shapes a rectangle with the given sources needs:
// one per country among the sources (the source itself or its country
// ancestor) whose own country file is not a source — a subdivision file does
// not hold its country's complete boundary relation. Countries with several
// ISO codes or without a polygon get none.
func countryShapes(sourceIDs []string) []countryShape {
	var out []countryShape
	for _, id := range sourceIDs {
		c, ok := regionCountry(id)
		if !ok || slices.Contains(sourceIDs, c.ID) {
			continue
		}
		iso, ok := osm.RegionISO(c.ID)
		if !ok {
			continue
		}
		shapeID, ok := database.CountryShapeOSMID(iso)
		if !ok || slices.ContainsFunc(out, func(x countryShape) bool { return x.id == shapeID }) {
			continue
		}
		poly, ok := osm.RegionPolygon(c.ID)
		if !ok {
			continue
		}
		name := c.Name
		if name == "" {
			name = c.Label
		}
		out = append(out, countryShape{id: shapeID, iso: iso, name: name, polygon: poly})
	}
	return out
}

// countryShapes inserts the country shapes of a rectangle into
// osm_boundaries (source_region = the area, so they leave with its data)
// and indexes them; none without the boundaries category
// (countryBoundariesWanted). Shape ids come from database.CountryShapeOSMID;
// the lookups there let any real boundary win over a shape.
func (s *steps) countryShapes(ctx context.Context, a Area) error {
	var shapes []countryShape
	if countryBoundariesWanted(a.Categories) {
		shapes = countryShapes(a.SourceIDs)
	}
	// Written also when the run is being stopped: the import is done.
	rctx, cancel := recordContext(ctx)
	defer cancel()
	err := pgx.BeginFunc(rctx, s.cfg.DB, func(tx pgx.Tx) error {
		ctx := rctx
		// Rows of an earlier pass that the import did not replace.
		if _, err := tx.Exec(ctx, `DELETE FROM osm_boundaries WHERE source_region = $1 AND osm_id > $2 AND osm_id <= $2 + 676`,
			a.ID, database.CountryShapeOSMIDBase); err != nil {
			return err
		}
		for _, c := range shapes {
			if _, err := tx.Exec(ctx, `
				INSERT INTO osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, geom, source_region)
				VALUES ($1, $2, 'administrative', 2, $3, ST_Multi(ST_MakeValid(ST_SetSRID(ST_GeomFromGeoJSON($4::text), 4326))), $5)`,
				c.id, c.name, c.iso, string(c.polygon), a.ID); err != nil {
				return fmt.Errorf("shape of %s: %w", c.iso, err)
			}
		}
		return nil
	})
	if err != nil {
		return &StepError{Code: CodeStepFailed, Message: "country shapes of area " + a.ID + ": " + err.Error(), Err: err}
	}
	if len(shapes) == 0 {
		return nil
	}
	codes := make([]string, len(shapes))
	for i, c := range shapes {
		codes[i] = c.iso
	}
	slog.Info("geodata: country shapes added", "area", a.ID, "countries", codes)
	if s.cfg.RefreshCountryIndex != nil {
		if err := s.cfg.RefreshCountryIndex(ctx, a.ID); err != nil {
			// Lookups test rows without an index row exactly and start a
			// background refresh themselves.
			slog.Warn("geodata: indexing the country shapes failed", "area", a.ID, "error", err)
		}
	}
	return nil
}
