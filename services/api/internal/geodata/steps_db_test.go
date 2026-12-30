package geodata

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Fakes of the pipeline packages
// ---------------------------------------------------------------------------

// fakePipeline stands in for the OSM pipeline. Its import and clear work on
// the test transaction, so that the steps' own queries see their effect.
type fakePipeline struct {
	h        *recHarness
	imports  []osm.PipelineConfig
	enriched []string
	enrichO  []osm.EnrichmentOptions
	cleared  []string
	// clearJobs are the jobs the regions were cleared for.
	clearJobs []string
	// importFn replaces the default import (one POI of the region).
	importFn func(ctx context.Context, reg osm.Region, cfg osm.PipelineConfig) error
	// onClear runs before the rows are removed.
	onClear func()
	// droppedStaging are the regions whose staging schema was dropped;
	// sweeps counts the drops of all staging schemas.
	droppedStaging []string
	sweeps         int
}

func (p *fakePipeline) RunPerRegionErr(ctx context.Context, reg osm.Region, cfg osm.PipelineConfig, _ osm.PhaseReporter) error {
	p.imports = append(p.imports, cfg)
	if p.importFn != nil {
		return p.importFn(ctx, reg, cfg)
	}
	insertPOI(p.h.t, p.h.tx, reg.ID, 9_000_000+int64(len(p.imports)), 10.5, 46.7)
	return nil
}

func (p *fakePipeline) RunEnrichmentAndSplittingErr(_ context.Context, filter string, opts osm.EnrichmentOptions, _ osm.PhaseReporter) error {
	p.enriched = append(p.enriched, filter)
	p.enrichO = append(p.enrichO, opts)
	return nil
}

func (p *fakePipeline) ClearRegionData(ctx context.Context, id, job string) error {
	if p.onClear != nil {
		p.onClear()
	}
	p.cleared = append(p.cleared, id)
	p.clearJobs = append(p.clearJobs, job)
	for _, sql := range []string{`DELETE FROM osm_pois WHERE source_region = $1`, `DELETE FROM osm_way_regions WHERE region_id = $1`} {
		if _, err := p.h.tx.Exec(ctx, sql, id); err != nil {
			return err
		}
	}
	return nil
}

func (p *fakePipeline) DropStagingSchema(_ context.Context, id string) error {
	p.droppedStaging = append(p.droppedStaging, id)
	return nil
}

func (p *fakePipeline) DropStagingSchemas(context.Context) ([]string, error) {
	p.sweeps++
	return nil, nil
}

// fakeFetcher stands in for the source downloads.
type fakeFetcher struct {
	downloads  []osm.SourceDownload
	patches    []int
	downloadFn func(ctx context.Context, d osm.SourceDownload) (osm.SourceDownloadResult, error)
	patchFn    func(ctx context.Context, path, url string, seq int) (osm.PatchResult, error)
}

var fakeHeaderTime = time.Date(2026, 11, 30, 20, 21, 56, 0, time.UTC)

func (f *fakeFetcher) Download(ctx context.Context, d osm.SourceDownload) (osm.SourceDownloadResult, error) {
	f.downloads = append(f.downloads, d)
	if f.downloadFn != nil {
		return f.downloadFn(ctx, d)
	}
	if err := d.StoreValidator(`"etag-1"`); err != nil {
		return osm.SourceDownloadResult{}, err
	}
	if err := os.WriteFile(d.Path, make([]byte, 4096), 0o644); err != nil {
		return osm.SourceDownloadResult{}, err
	}
	if err := d.StoreValidator(""); err != nil {
		return osm.SourceDownloadResult{}, err
	}
	return osm.SourceDownloadResult{Size: 4096, Header: osm.PBFHeader{
		ReplicationURL: "https://example.invalid/updates", Sequence: 4200, Timestamp: fakeHeaderTime,
	}}, nil
}

func (f *fakeFetcher) Patch(ctx context.Context, path, url string, seq int) (osm.PatchResult, error) {
	f.patches = append(f.patches, seq)
	if f.patchFn != nil {
		return f.patchFn(ctx, path, url, seq)
	}
	return osm.PatchResult{Sequence: seq + 3, Timestamp: fakeHeaderTime.Add(72 * time.Hour), Patched: true, Diffs: 3}, nil
}

func (f *fakeFetcher) Allowed(u string) bool { return u == "https://example.invalid/updates" }

type fakeCoverage struct {
	loaded  bool
	reloads int
}

func (c *fakeCoverage) Reload() (bool, error) { c.reloads++; c.loaded = true; return true, nil }
func (c *fakeCoverage) Loaded() bool          { return c.loaded }

type fakeTiles struct {
	opts []routing.RebuildOptions
	err  error
	// cells are the tiles a build writes.
	cells []Cell
	// skip are the requested tiles the builder reports as having no data.
	skip []Cell
}

func (f *fakeTiles) RebuildTilesOpts(_ context.Context, _ *pgxpool.Pool, o routing.RebuildOptions) error {
	f.opts = append(f.opts, o)
	if o.Skipped != nil && len(f.skip) > 0 {
		o.Skipped(tileIDsOf(f.skip))
	}
	if f.err != nil {
		return f.err
	}
	for _, c := range f.cells {
		name, _ := c.FileName()
		if err := os.WriteFile(filepath.Join(o.TileDir, name), make([]byte, 512), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// stepEnv wires the real steps with fakes of the pipeline packages.
type stepEnv struct {
	h        *recHarness
	dirs     Dirs
	pipe     *fakePipeline
	fetch    *fakeFetcher
	cov      *fakeCoverage
	tiles    *fakeTiles
	mu       sync.Mutex
	reloads  []ReloadKind
	removed  int
	demFn    func(cells []dem.HGTCell) []dem.CellResult
	segFn    func(tiles []string) []osm.SegmentOutcome
	covOpts  []coverage.BuildCoverageOptions
	covCells []Cell
	covSkip  []Cell // requested tiles the coverage builder reports as having no data
	steps    *Steps
}

func newStepEnv(t *testing.T) *stepEnv {
	base := t.TempDir()
	dirs := Dirs{
		OSM: filepath.Join(base, "osm"), DEM: filepath.Join(base, "dem"), BRouter: filepath.Join(base, "segments"),
		Routing: filepath.Join(base, "tiles"), Coverage: filepath.Join(base, "coverage"),
	}
	for _, d := range []string{dirs.OSM, dirs.DEM, dirs.BRouter, dirs.Routing, dirs.Coverage} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := newRecHarness(t)
	e := &stepEnv{h: h, dirs: dirs, fetch: &fakeFetcher{}, cov: &fakeCoverage{loaded: true}, tiles: &fakeTiles{}}
	e.pipe = &fakePipeline{h: h}
	e.steps = NewSteps(StepsConfig{
		DB: h.tx, Dirs: dirs, Pipeline: e.pipe, Sources: e.fetch, Coverage: e.cov, Tiles: e.tiles,
		Reload: func(_ context.Context, k ReloadKind) error {
			e.mu.Lock()
			e.reloads = append(e.reloads, k)
			e.mu.Unlock()
			return nil
		},
		OSMRemoved: func() { e.removed++ },
		DownloadDEM: func(_ context.Context, cfg dem.DEMSourceConfig, cells []dem.HGTCell, _ func(int64, int64)) ([]dem.CellResult, error) {
			if !cfg.SkipDiskCheck || cfg.OutputDir != filepath.Join(dirs.DEM, "glo30") {
				t.Errorf("dem config = %+v", cfg)
			}
			if e.demFn != nil {
				return e.demFn(cells), nil
			}
			out := make([]dem.CellResult, len(cells))
			for i, c := range cells {
				out[i] = dem.CellResult{Cell: c, Outcome: dem.CellDownloaded, Bytes: 1000}
			}
			return out, nil
		},
		DownloadSegments: func(_ context.Context, tiles []string, dir string, _ osm.SegmentDownloadOptions) ([]osm.SegmentOutcome, error) {
			if dir != dirs.BRouter {
				t.Errorf("segment dir = %s", dir)
			}
			if e.segFn != nil {
				return e.segFn(tiles), nil
			}
			out := make([]osm.SegmentOutcome, len(tiles))
			for i, id := range tiles {
				out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellDownloaded, Bytes: 5000}
			}
			return out, nil
		},
		BuildCoverage: func(_ context.Context, o coverage.BuildCoverageOptions, _ func(int64, int64)) error {
			e.covOpts = append(e.covOpts, o)
			if o.Skipped != nil && len(e.covSkip) > 0 {
				o.Skipped(tileIDsOf(e.covSkip))
			}
			for _, c := range e.covCells {
				name, _ := c.FileName()
				for _, l := range CoverageLayers {
					if err := os.MkdirAll(filepath.Join(o.BaseDir, l), 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(o.BaseDir, l, name), make([]byte, 100), 0o644); err != nil {
						return err
					}
				}
			}
			return nil
		},
	})
	return e
}

// useRealSteps routes the harness's steps to the real ones.
func (e *stepEnv) useRealSteps(ids ...StepID) {
	for _, id := range ids {
		e.h.override[id] = e.steps.StepSet[id]
	}
}

func (e *stepEnv) run(id StepID, in StepInput) (StepResult, error) {
	return e.steps.RunStep(context.Background(), id, in)
}

func (e *stepEnv) writeFile(name string, size int) string {
	e.h.t.Helper()
	p := filepath.Join(e.dirs.OSM, name)
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		e.h.t.Fatal(err)
	}
	return p
}

func (e *stepEnv) source(id string) Source {
	e.h.t.Helper()
	s, err := GetSource(context.Background(), e.h.tx, id)
	if err != nil {
		e.h.t.Fatal(err)
	}
	return s
}

func fileGone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func stepCode(err error) string {
	if se, ok := errors.AsType[*StepError](err); ok {
		return se.Code
	}
	return ""
}

// ---------------------------------------------------------------------------
// Removal
// ---------------------------------------------------------------------------

func TestSteps_DeleteRemovesRowsAreaAndUnsharedSourceFile(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-del", FeatureOSMData)
	// Two areas sharing one source file: deleting one keeps the file.
	// (CreateArea refuses a catalogue area with another area's source, so
	// the rows are written as they are.)
	if err := EnsureSource(context.Background(), h.tx, "st-shared", "https://example.invalid/st-shared.osm.pbf"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"st-shared-a", "st-shared-b"} {
		if err := InsertAreaRow(context.Background(), h.tx, Area{ID: id, Kind: AreaKindCatalog, Label: "Testland " + id,
			BBox: recBBox, Features: []Feature{FeatureOSMData}, SourceIDs: []string{"st-shared"},
			AutoUpdate: true, DesiredRev: 1}); err != nil {
			t.Fatal(err)
		}
	}
	h.settle("st-del")
	h.settle("st-shared-a")
	insertPOI(t, h.tx, "st-del", 8_100_001, 10.5, 46.7)
	insertWayRegion(t, h.tx, "st-del", 8_100_002)
	insertPOI(t, h.tx, "st-shared-a", 8_100_003, 10.5, 46.7)
	insertLegacyRegion(t, h.tx, "st-del", "imported", 10)
	own := []string{
		e.writeFile("st-del-latest.osm.pbf", 3000), e.writeFile("st-del-latest-filtered.osm.pbf", 1000),
		e.writeFile("st-del-latest.osm.pbf.part", 500), e.writeFile("st-del-latest-patched.osm.pbf", 200),
	}
	shared := e.writeFile("st-shared-latest.osm.pbf", 3000)
	h.exec(`UPDATE geo_sources SET size_bytes = 3000, download_validator = 'v' WHERE id = 'st-del'`)
	for _, id := range []string{"st-del", "st-shared-a"} {
		if _, err := RequestDelete(context.Background(), h.tx, id, ActionOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	e.useRealSteps(StepOSMRemove, StepSourceRemove)

	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, id := range []string{"st-del", "st-shared-a"} {
		if _, err := GetArea(context.Background(), h.tx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("area %s not deleted: %v", id, err)
		}
	}
	var rows int
	if err := h.tx.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM osm_pois WHERE source_region IN ('st-del','st-shared-a'))
		     + (SELECT count(*) FROM osm_way_regions WHERE region_id = 'st-del')
		     + (SELECT count(*) FROM osm_import_regions WHERE region_id = 'st-del')`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || !slices.Equal(e.pipe.cleared, []string{"st-del", "st-shared-a"}) {
		t.Fatalf("rows left %d, cleared %v", rows, e.pipe.cleared)
	}
	// The removal names the run, so that it commits only while the run owns the area.
	if !slices.Equal(e.pipe.clearJobs, []string{h.jobID, h.jobID}) {
		t.Fatalf("cleared for jobs %v, want the run %s", e.pipe.clearJobs, h.jobID)
	}
	for _, p := range own {
		if !fileGone(t, p) {
			t.Fatalf("%s not deleted", filepath.Base(p))
		}
	}
	if fileGone(t, shared) {
		t.Fatal("the file another area lists was deleted")
	}
	src := e.source("st-del")
	if src.State != SourceKnown || src.Sequence != nil || src.SourceTimestamp != nil || src.DownloadValidator != nil || src.SizeBytes == nil || *src.SizeBytes != 3000 {
		t.Fatalf("source after removal: %+v", src)
	}
	if e.source("st-shared").State != SourcePresent {
		t.Fatal("shared source row changed")
	}
	if e.removed != 2 || !slices.Contains(e.reloads, ReloadOSM) {
		t.Fatalf("osm removed callbacks %d, reloads %v", e.removed, e.reloads)
	}
}

func TestSteps_RemovingOSMDataDeletesRowsAndKeepsTheArea(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-rmosm", FeatureOSMData, FeatureElevation)
	h.settle("st-rmosm")
	insertPOI(t, h.tx, "st-rmosm", 8_200_001, 10.5, 46.7)
	file := e.writeFile("st-rmosm-latest.osm.pbf", 2000)
	if _, err := PatchArea(context.Background(), h.tx, "st-rmosm",
		AreaPatch{Features: []Feature{FeatureElevation}, ConfirmRemoveOSM: true}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	e.useRealSteps(StepOSMRemove, StepSourceRemove)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	a := h.area("st-rmosm")
	if a.Pending() || a.OSMGeneration != 0 || a.HasFeature(FeatureOSMData) {
		t.Fatalf("area after remove_osm: %+v", a)
	}
	var n int
	if err := h.tx.QueryRow(context.Background(), `SELECT count(*) FROM osm_pois WHERE source_region = 'st-rmosm'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows left: %d %v", n, err)
	}
	if !fileGone(t, file) || e.source("st-rmosm").State != SourceKnown {
		t.Fatal("source not removed")
	}
}

func TestSteps_RemovalRunsOnAFullDiskWithTheGuardPaused(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-full", FeatureOSMData)
	h.settle("st-full")
	e.writeFile("st-full-latest.osm.pbf", 1000)
	if _, err := RequestDelete(context.Background(), h.tx, "st-full", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	// Below half the reserve: every disk check fails.
	h.planner = recPlanner{}
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		return tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Bytes: 1 << 30}}}
	}
	h.diskArgs = nil
	pausedDuringClear := false
	e.pipe.onClear = func() {
		h.rep.mu.Lock()
		pausedDuringClear = len(h.rep.paused) > 0 && h.rep.paused[len(h.rep.paused)-1]
		h.rep.mu.Unlock()
	}
	e.useRealSteps(StepOSMRemove, StepSourceRemove)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !pausedDuringClear || len(h.diskArgs) != 0 {
		t.Fatalf("guard paused %v, disk checks %d", pausedDuringClear, len(h.diskArgs))
	}
	if _, err := GetArea(context.Background(), h.tx, "st-full"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("area not deleted: %v", err)
	}
}

// ---------------------------------------------------------------------------
// OSM steps
// ---------------------------------------------------------------------------

func TestSteps_SourceFetchDownloadsAndRecordsTheSource(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("st-dl", FeatureOSMData)
	res, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}, Reporter: h.rep})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !res.Wrote || res.Stats.SourceBytes != 4096 || res.Stats.VolumeBytes[tasks.VolumeOSM] != 4096 ||
		res.Stats.Fetch != FetchDownload {
		t.Fatalf("result %+v", res)
	}
	d := e.fetch.downloads[0]
	if d.Path != filepath.Join(e.dirs.OSM, "st-dl-latest.osm.pbf") || d.Validator != "" || d.URL != "https://example.invalid/st-dl-latest.osm.pbf" {
		t.Fatalf("download %+v", d)
	}
	s := e.source("st-dl")
	if s.State != SourcePresent || *s.SizeBytes != 4096 || *s.Sequence != 4200 || !s.SourceTimestamp.Equal(fakeHeaderTime) ||
		*s.ReplicationURL != "https://example.invalid/updates" || s.DownloadValidator != nil || s.FetchedAt == nil {
		t.Fatalf("source %+v", s)
	}
	// Present and no refresh: nothing to do.
	if res, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil || !res.NoWork {
		t.Fatalf("second fetch: %+v %v", res, err)
	}
}

func TestSteps_SourceFetchPatchesAndHandlesTooOld(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("st-patch", FeatureOSMData)
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	refresh := Work{Rev: 1, RefreshAt: &now}
	if res, err := e.run(StepSourceFetch, StepInput{Area: a, Work: refresh}); err != nil || res.Stats.Fetch != FetchPatch {
		t.Fatalf("patch: %+v %v", res.Stats, err)
	}
	s := e.source("st-patch")
	if !slices.Equal(e.fetch.patches, []int{4200}) || *s.Sequence != 4203 || s.PatchedAt == nil ||
		!s.SourceTimestamp.Equal(fakeHeaderTime.Add(72*time.Hour)) {
		t.Fatalf("after patch: patches %v source %+v", e.fetch.patches, s)
	}

	e.fetch.patchFn = func(context.Context, string, string, int) (osm.PatchResult, error) {
		return osm.PatchResult{}, osm.ErrTooOld
	}
	_, err := e.run(StepSourceFetch, StepInput{Area: a, Work: refresh})
	if se, ok := errors.AsType[*StepError](err); !ok || se.Code != CodeSourceTooOld || se.Params["download_bytes"] != int64(4096) {
		t.Fatalf("too old: %v", err)
	}
	if len(e.fetch.downloads) != 1 {
		t.Fatal("downloaded without the op")
	}
	refresh.Ops = []Op{OpRedownloadIfTooOld}
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: refresh}); err != nil || len(e.fetch.downloads) != 2 {
		t.Fatalf("too old with redownload_if_too_old: %v, downloads %d", err, len(e.fetch.downloads))
	}
}

func TestSteps_ImportAndEnrichDriveThePipeline(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("st-imp", FeatureOSMData)
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	res, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}})
	if err != nil || res.NoData || !res.Wrote || res.Stats.SourceBytes != 4096 {
		t.Fatalf("import: %+v %v", res, err)
	}
	cfg := e.pipe.imports[0]
	if !cfg.LocalPBFOnly || !cfg.SkipDiskCheck || cfg.SourcePath != filepath.Join(e.dirs.OSM, "st-imp-latest.osm.pbf") ||
		!slices.Equal(cfg.Categories, AllCategories()) {
		t.Fatalf("pipeline config %+v", cfg)
	}
	if !slices.Contains(e.reloads, ReloadOSM) {
		t.Fatalf("reloads %v", e.reloads)
	}

	// An import without rows succeeds with NoData.
	e.pipe.importFn = func(context.Context, osm.Region, osm.PipelineConfig) error { return nil }
	h.exec(`DELETE FROM osm_pois WHERE source_region = 'st-imp'`)
	if res, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil || !res.NoData {
		t.Fatalf("empty import: %+v %v", res, err)
	}
	// The pipeline's missing-source code becomes the area's.
	e.pipe.importFn = func(context.Context, osm.Region, osm.PipelineConfig) error {
		return &osm.PipelineError{Code: osm.CodeSourceMissing, Message: "missing"}
	}
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); stepCode(err) != CodeSourceMissing {
		t.Fatalf("missing source: %v", err)
	}
	e.pipe.importFn = func(context.Context, osm.Region, osm.PipelineConfig) error {
		return &osm.PipelineError{Code: "osm.import.osm2pgsql_failed"}
	}
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); stepCode(err) != "osm.import.osm2pgsql_failed" {
		t.Fatalf("pipeline code: %v", err)
	}

	// Enrichment: nothing runs without ways, then with NoGlobalFallback.
	if res, err := e.run(StepOSMEnrich, StepInput{Area: a}); err != nil || res.NoWork || len(e.pipe.enriched) != 0 {
		t.Fatalf("enrich without ways: %+v %v %v", res, err, e.pipe.enriched)
	}
	insertWayRegion(t, h.tx, "st-imp", 8_300_001)
	const enrichJob = "5f0c8a52-3d1e-4b7a-9c46-2e8f7a1b6d03"
	if _, err := e.run(StepOSMEnrich, StepInput{JobID: enrichJob, Area: a}); err != nil || !slices.Equal(e.pipe.enriched, []string{"st-imp"}) ||
		!e.pipe.enrichO[0].NoGlobalFallback || e.pipe.enrichO[0].Extent != nil {
		// A catalogue area enriches the extent of its ways.
		t.Fatalf("enrich: %v %v %+v", err, e.pipe.enriched, e.pipe.enrichO)
	}
	// The enrichment names the run and the area it has to own at its commit.
	if o := e.pipe.enrichO[0]; o.JobID != enrichJob || o.AreaID != "st-imp" {
		t.Fatalf("enrich owner: job %q area %q", o.JobID, o.AreaID)
	}
	b := a
	b.Categories = []string{"summits"}
	if _, err := e.run(StepOSMEnrich, StepInput{Area: b}); err != nil || len(e.pipe.enriched) != 1 {
		t.Fatalf("enrich without the ways category ran: %v", e.pipe.enriched)
	}
}

// ---------------------------------------------------------------------------
// Grid steps
// ---------------------------------------------------------------------------

// gridBBox holds three elevation cells N46E010..N46E012, two coverage and
// routing cells' worth of extent, and one segment.
var gridBBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 12.8, MaxLat: 46.9}

func TestSteps_DEMDownloadRecordsEveryCellOutcome(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-dem", FeatureElevation)
	a.BBox = gridBBox
	e.demFn = func(cells []dem.HGTCell) []dem.CellResult {
		return []dem.CellResult{
			{Cell: cells[0], Outcome: dem.CellDownloaded, Bytes: 2500},
			{Cell: cells[1], Outcome: dem.CellNoData},
			{Cell: cells[2], Outcome: dem.CellFailed, Err: errors.New("server error")},
		}
	}
	res, err := e.run(StepDEMDownload, StepInput{Area: a})
	if stepCode(err) != CodeCellsFailed {
		t.Fatalf("err = %v", err)
	}
	if res.CellsAdded != 1 || res.Stats.Cells != 3 || res.Stats.VolumeBytes[tasks.VolumeDEM] != 2500 {
		t.Fatalf("result %+v", res)
	}
	rows, err := ListArtifacts(context.Background(), e.h.tx, KindDEMCell, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows["N46E010"].State != ArtifactPresent || rows["N46E011"].State != ArtifactEmpty || rows["N46E012"].State != ArtifactFailed {
		t.Fatalf("rows %+v", rows)
	}
	if !slices.Equal(e.reloads, []ReloadKind{ReloadElevation}) {
		t.Fatalf("reloads %v", e.reloads)
	}
	// The next attempt asks only for the failed cell.
	var asked []dem.HGTCell
	e.demFn = func(cells []dem.HGTCell) []dem.CellResult {
		asked = cells
		return []dem.CellResult{{Cell: cells[0], Outcome: dem.CellDownloaded, Bytes: 1}}
	}
	if _, err := e.run(StepDEMDownload, StepInput{Area: a}); err != nil || len(asked) != 1 || asked[0] != (dem.HGTCell{Lat: 46, Lon: 12}) {
		t.Fatalf("retry: %v, asked %v", err, asked)
	}
	if res, err := e.run(StepDEMDownload, StepInput{Area: a}); err != nil || !res.NoWork {
		t.Fatalf("complete: %+v %v", res, err)
	}
}

func TestSteps_SegmentsRecordNoDataAsEmpty(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-seg", FeatureRoutingBRouter)
	a.BBox = BBox{MinLon: 8, MinLat: 46, MaxLon: 12, MaxLat: 48} // E5_N45, E10_N45
	e.segFn = func(tiles []string) []osm.SegmentOutcome {
		return []osm.SegmentOutcome{{Tile: tiles[0], Outcome: osm.CellNoData}, {Tile: tiles[1], Outcome: osm.CellDownloaded, Bytes: 7000}}
	}
	res, err := e.run(StepBRouterSegments, StepInput{Area: a})
	if err != nil || !res.Wrote || res.Stats.VolumeBytes[tasks.VolumeBRouter] != 7000 {
		t.Fatalf("segments: %+v %v", res, err)
	}
	rows, _ := ListArtifacts(context.Background(), e.h.tx, KindBRouterSegment, nil)
	if rows["E5_N45"].State != ArtifactEmpty || rows["E10_N45"].State != ArtifactPresent {
		t.Fatalf("rows %+v", rows)
	}
}

// A cell found on disk without its row (a run killed after the file was
// written) is new to the area: it counts as added and written, so the
// elevation readers reload and the routing tiles are rebuilt with it.
func TestSteps_FoundCellsCountAsAdded(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-found", FeatureElevation)
	e.demFn = func(cells []dem.HGTCell) []dem.CellResult {
		return []dem.CellResult{{Cell: cells[0], Outcome: dem.CellSkipped, Bytes: 2500}}
	}
	res, err := e.run(StepDEMDownload, StepInput{Area: a})
	if err != nil || res.CellsAdded != 1 || !res.Wrote || res.Stats.VolumeBytes != nil {
		t.Fatalf("dem: %+v %v", res, err)
	}
	if !slices.Equal(e.reloads, []ReloadKind{ReloadElevation}) {
		t.Fatalf("reloads %v", e.reloads)
	}
	b := e.h.addArea("st-found-seg", FeatureRoutingBRouter)
	e.segFn = func(tiles []string) []osm.SegmentOutcome {
		return []osm.SegmentOutcome{{Tile: tiles[0], Outcome: osm.CellSkipped, Bytes: 7000}}
	}
	if res, err := e.run(StepBRouterSegments, StepInput{Area: b}); err != nil || !res.Wrote {
		t.Fatalf("segments: %+v %v", res, err)
	}
}

func TestSteps_CoverageBuildRecordsCellsAndReloads(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-cov", FeatureOSMData, FeatureCoverage)
	a.BBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 11.8, MaxLat: 46.9} // 46_10, 46_11
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 10}}
	started := time.Now().Add(-time.Minute).UTC()
	res, err := e.run(StepCoverageBuild, StepInput{Area: a, Attempt: Attempt{StepStarted: map[string]time.Time{string(StepCoverageBuild): started}}})
	if err != nil || res.Stats.Cells != 2 || res.Stats.VolumeBytes[tasks.VolumeCoverage] != int64(100*len(CoverageLayers)) {
		t.Fatalf("coverage: %+v %v", res, err)
	}
	// Exactly the missing cells are built; discovery covers their whole box.
	o := e.covOpts[0]
	wantBox := BBox{MinLon: 10, MinLat: 46, MaxLon: 12, MaxLat: 47}.LatLon()
	wantCells := []uint32{graph.TileIDFromCoord(46.5, 10.5), graph.TileIDFromCoord(46.5, 11.5)}
	if o.BaseDir != e.dirs.Coverage || o.BBox == nil || *o.BBox != wantBox || !slices.Equal(o.Cells, wantCells) ||
		!o.KeepNewerThan.Equal(started) {
		t.Fatalf("options %+v", o)
	}
	rows, _ := ListArtifacts(context.Background(), e.h.tx, KindCoverageTile, nil)
	if rows["46_10"].State != ArtifactPresent || rows["46_11"].State != ArtifactEmpty {
		t.Fatalf("rows %+v", rows)
	}
	// The coverage hooks run once (they re-open the handle); the step does
	// not re-open it a second time itself.
	if e.cov.reloads != 0 || !slices.Equal(e.reloads, []ReloadKind{ReloadCoverage}) {
		t.Fatalf("coverage reloads %d, hooks %v", e.cov.reloads, e.reloads)
	}
}

// A failing coverage hook fails the step; without hooks the step re-opens
// the handle itself.
func TestSteps_CoverageBuildReloadsOnce(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-cov-reload", FeatureOSMData, FeatureCoverage)
	failing := NewSteps(StepsConfig{
		DB: e.h.tx, Dirs: e.dirs, Coverage: e.cov,
		Reload:        func(context.Context, ReloadKind) error { return errors.New("hook failed") },
		BuildCoverage: func(context.Context, coverage.BuildCoverageOptions, func(int64, int64)) error { return nil },
	})
	if _, err := failing.RunStep(context.Background(), StepCoverageBuild, StepInput{Area: a}); stepCode(err) != CodeCoverageFailed {
		t.Fatalf("failing hook: %v", err)
	}
	plain := NewSteps(StepsConfig{
		DB: e.h.tx, Dirs: e.dirs, Coverage: e.cov,
		BuildCoverage: func(context.Context, coverage.BuildCoverageOptions, func(int64, int64)) error { return nil },
	})
	if _, err := plain.RunStep(context.Background(), StepCoverageBuild, StepInput{Area: a}); err != nil || e.cov.reloads != 1 {
		t.Fatalf("without hooks: %v, handle reloads %d", err, e.cov.reloads)
	}
}

// A build that returns nil after the run was stopped (a builder that missed
// the cancellation) does not count as done: the step reports the stop, so
// the attempt does not list it and a continued attempt builds again.
func TestSteps_BuildStepsStoppedWithoutErrorAreNotDone(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-stop", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	a.BBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 10.8, MaxLat: 46.9}
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 10}}
	e.tiles.cells = []Cell{{Kind: KindRoutingTile, Lat: 46, Lon: 10}}
	for _, step := range []StepID{StepCoverageBuild, StepRoutingTiles} {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(tasks.ErrCauseShutdown)
		res, err := e.steps.RunStep(ctx, step, StepInput{Area: a})
		if !errors.Is(err, tasks.ErrCauseShutdown) || res.Wrote {
			t.Fatalf("%s: %+v %v", step, res, err)
		}
	}
	// The run was stopped before the steps read which cells to build.
	if len(e.covOpts) != 0 || len(e.tiles.opts) != 0 {
		t.Fatalf("builds: coverage %d tiles %d", len(e.covOpts), len(e.tiles.opts))
	}
	// A builder that misses the stop and returns nil.
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 10}}
	for _, step := range []StepID{StepCoverageBuild, StepRoutingTiles} {
		ctx, cancel := context.WithCancelCause(context.Background())
		stopping := NewSteps(StepsConfig{
			DB: e.h.tx, Dirs: e.dirs, Coverage: e.cov,
			Tiles: stopTiles{cancel: cancel},
			BuildCoverage: func(context.Context, coverage.BuildCoverageOptions, func(int64, int64)) error {
				cancel(tasks.ErrCauseShutdown)
				return nil
			},
		})
		res, err := stopping.RunStep(ctx, step, StepInput{Area: a})
		if !errors.Is(err, tasks.ErrCauseShutdown) || res.Wrote {
			t.Fatalf("%s: %+v %v", step, res, err)
		}
	}
	// Nothing was recorded for the stopped builds.
	for _, k := range []CellKind{KindCoverageTile, KindRoutingTile} {
		if rows, _ := ListArtifacts(context.Background(), e.h.tx, k, nil); len(rows) != 0 {
			t.Fatalf("%s rows %+v", k, rows)
		}
	}
	if len(e.reloads) != 0 {
		t.Fatalf("reloads %v", e.reloads)
	}
}

// stopTiles is a tile builder that stops the run and returns nil.
type stopTiles struct{ cancel context.CancelCauseFunc }

func (s stopTiles) RebuildTilesOpts(context.Context, *pgxpool.Pool, routing.RebuildOptions) error {
	s.cancel(tasks.ErrCauseShutdown)
	return nil
}

func TestSteps_RoutingTilesRefuseWithoutCoverage(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-tiles", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	e.cov.loaded = false
	if _, err := e.run(StepRoutingTiles, StepInput{Area: a}); stepCode(err) != CodeCoverageNotLoaded || len(e.tiles.opts) != 0 {
		t.Fatalf("not loaded: %v, builds %d", err, len(e.tiles.opts))
	}
	// Without a handle at all.
	noHandle := NewSteps(StepsConfig{DB: e.h.tx, Dirs: e.dirs, Tiles: e.tiles})
	if _, err := noHandle.RunStep(context.Background(), StepRoutingTiles, StepInput{Area: a}); stepCode(err) != CodeCoverageNotLoaded {
		t.Fatalf("no handle: %v", err)
	}
	// The builder's own refusal maps to the same code.
	e.cov.loaded = true
	e.tiles.err = routing.ErrCoverageNotLoaded
	if _, err := e.run(StepRoutingTiles, StepInput{Area: a}); stepCode(err) != CodeCoverageNotLoaded {
		t.Fatalf("builder refusal: %v", err)
	}
	if !e.tiles.opts[0].RequireCoverage {
		t.Fatal("RequireCoverage not set")
	}
}

func TestSteps_RoutingTilesBuildTheBBox(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-build", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	a.BBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 11.8, MaxLat: 46.9}
	e.tiles.cells = []Cell{{Kind: KindRoutingTile, Lat: 46, Lon: 11}}
	started := time.Now().Add(-time.Hour).UTC()
	in := StepInput{Area: a, Attempt: Attempt{StepStarted: map[string]time.Time{string(StepRoutingTiles): started}}}
	res, err := e.run(StepRoutingTiles, in)
	if err != nil || res.Stats.Cells != 2 {
		t.Fatalf("tiles: %+v %v", res, err)
	}
	// Exactly the cells to build (not the inclusive bbox filter), replacing
	// existing files; tiles written since the step began are kept; the
	// landmarks are left to the run's phase.
	o := e.tiles.opts[0]
	wantCells := []uint32{graph.TileIDFromCoord(46.5, 10.5), graph.TileIDFromCoord(46.5, 11.5)}
	if o.TileDir != e.dirs.Routing || o.FilterBBox != [4]float64{} || !slices.Equal(o.Cells, wantCells) || !o.Force ||
		!o.KeepNewerThan.Equal(started) || !o.RequireCoverage || !o.SkipLandmarks || len(o.HGTDirs) == 0 {
		t.Fatalf("options %+v", o)
	}
	rows, _ := ListArtifacts(context.Background(), e.h.tx, KindRoutingTile, nil)
	if rows["46_11"].State != ArtifactPresent || rows["46_10"].State != ArtifactEmpty {
		t.Fatalf("rows %+v", rows)
	}
	// The builder reloaded this process's tile reader: no routing hook runs.
	if slices.Contains(e.reloads, ReloadRouting) {
		t.Fatalf("reloads %v", e.reloads)
	}
	// Both cells carry the version they were built from.
	for id, r := range rows {
		if r.InputVersion == nil {
			t.Fatalf("%s without version", id)
		}
	}
	// Nothing changed: the step builds nothing.
	if res, err := e.run(StepRoutingTiles, in); err != nil || !res.NoWork || len(e.tiles.opts) != 1 {
		t.Fatalf("current: %+v %v, builds %d", res, err, len(e.tiles.opts))
	}
	// The rebuild op builds every cell of the bbox with force.
	in.Work = Work{Ops: []Op{OpRebuild}}
	if _, err := e.run(StepRoutingTiles, in); err != nil || len(e.tiles.opts) != 2 ||
		!slices.Equal(e.tiles.opts[1].Cells, wantCells) || !e.tiles.opts[1].Force {
		t.Fatalf("rebuild: %v, builds %+v", err, e.tiles.opts)
	}
	e.tiles.err = routing.ErrRebuildInProgress
	if _, err := e.run(StepRoutingTiles, in); stepCode(err) != CodeRebuildInProgress {
		t.Fatalf("in progress: %v", err)
	}
}

// ---------------------------------------------------------------------------
// The real steps in a run
// ---------------------------------------------------------------------------

func TestSteps_FullRunRecordsEveryStepAndReloads(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-full-run", AllFeatures...)
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 10}}
	e.tiles.cells = []Cell{{Kind: KindRoutingTile, Lat: 46, Lon: 10}}
	insertWayRegion(t, h.tx, "st-full-run", 8_400_001)
	e.useRealSteps(ApplySteps...)

	rl := NewReloader(ReloaderConfig{DB: h.tx, Invalidate: func() {}})
	if _, err := rl.CheckVersion(context.Background()); err != nil {
		t.Fatal(err)
	}
	fired := map[ReloadKind]int{}
	for _, k := range ReloadKinds {
		rl.Register(k, "count", func(context.Context) error { fired[k]++; return nil })
	}
	// Route the steps' local reloads and the run's version bump to the
	// reloader, as the wiring does.
	e.steps = NewSteps(StepsConfig{
		DB: h.tx, Dirs: e.dirs, Pipeline: e.pipe, Sources: e.fetch, Coverage: e.cov, Tiles: e.tiles,
		Reload: rl.Reload, DownloadDEM: func(_ context.Context, _ dem.DEMSourceConfig, cells []dem.HGTCell, _ func(int64, int64)) ([]dem.CellResult, error) {
			out := make([]dem.CellResult, len(cells))
			for i, c := range cells {
				out[i] = dem.CellResult{Cell: c, Outcome: dem.CellDownloaded, Bytes: 10}
			}
			return out, nil
		},
		DownloadSegments: func(_ context.Context, tiles []string, _ string, _ osm.SegmentDownloadOptions) ([]osm.SegmentOutcome, error) {
			out := make([]osm.SegmentOutcome, len(tiles))
			for i, id := range tiles {
				out[i] = osm.SegmentOutcome{Tile: id, Outcome: osm.CellDownloaded, Bytes: 10}
			}
			return out, nil
		},
		BuildCoverage: func(_ context.Context, o coverage.BuildCoverageOptions, _ func(int64, int64)) error {
			for _, l := range CoverageLayers {
				if err := os.MkdirAll(filepath.Join(o.BaseDir, l), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(o.BaseDir, l, "46_10.bin"), []byte{1}, 0o644); err != nil {
					return err
				}
			}
			return nil
		},
	})
	e.useRealSteps(ApplySteps...)
	cfg := h.reconciler().cfg
	cfg.VersionChanged = func(ctx context.Context, v int64) { h.versions = append(h.versions, v); rl.VersionBumped(ctx, v) }
	r := NewReconciler(cfg)
	h.calls = nil
	if err := r.Run(context.Background(), tasks.RunContext{JobID: h.jobID, UserID: tasks.SystemUserID, Reporter: h.rep, TriggeredBy: tasks.TriggerManual}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("st-full-run"); !slices.Equal(got, allSteps) {
		t.Fatalf("steps = %v", got)
	}
	a := h.area("st-full-run")
	if a.Pending() || a.LastError != nil || a.OSMGeneration != 1 {
		t.Fatalf("area %+v", a)
	}
	// The tile build reloads this process's tile reader itself: the routing
	// hooks do not run a second time.
	if fired[ReloadElevation] != 1 || fired[ReloadCoverage] != 1 || fired[ReloadRouting] != 0 || fired[ReloadOSM] != 1 {
		t.Fatalf("hooks fired %v", fired)
	}
	if len(h.versions) != 1 {
		t.Fatalf("version bumps %v", h.versions)
	}
	// This process saw its own bump: the next check reloads nothing.
	if ran, err := rl.CheckVersion(context.Background()); err != nil || ran {
		t.Fatalf("check after own bump: ran %v err %v", ran, err)
	}
	if s := e.source("st-full-run"); s.State != SourcePresent {
		t.Fatalf("source %+v", s)
	}
	for _, k := range []CellKind{KindDEMCell, KindBRouterSegment, KindCoverageTile, KindRoutingTile} {
		c, err := CountCells(context.Background(), h.tx, k, CellIDsFor(k, a.BBox))
		if err != nil || c.Present == 0 {
			t.Fatalf("%s cells %+v %v", k, c, err)
		}
	}
}

func TestSteps_StoppedDownloadContinuesWithItsValidator(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	h.addArea("st-resume", FeatureOSMData)
	e.useRealSteps(StepSourceFetch, StepOSMImport)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	e.fetch.downloadFn = func(ctx context.Context, d osm.SourceDownload) (osm.SourceDownloadResult, error) {
		if err := d.StoreValidator(`"etag-part"`); err != nil {
			return osm.SourceDownloadResult{}, err
		}
		if err := os.WriteFile(osm.PartPath(d.Path), make([]byte, 100), 0o644); err != nil {
			return osm.SourceDownloadResult{}, err
		}
		cancel(tasks.ErrCauseShutdown)
		return osm.SourceDownloadResult{}, ctx.Err()
	}
	if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tasks.ErrCauseShutdown) {
		t.Fatalf("run = %v", err)
	}
	s := e.source("st-resume")
	a := h.area("st-resume")
	if s.DownloadValidator == nil || *s.DownloadValidator != `"etag-part"` || a.LastError != nil ||
		a.Attempt.StepStarted[string(StepSourceFetch)].IsZero() || a.Attempt.IsDone(string(StepSourceFetch)) {
		t.Fatalf("after the stop: source %+v area attempt %+v error %+v", s, a.Attempt, a.LastError)
	}
	// The run after the restart continues the part with the stored validator.
	h.exec(`UPDATE background_jobs SET status = 'failed', error = 'shutdown' WHERE id = $1`, h.jobID)
	h.jobID = h.newJob("geodata.reconcile", "running", "", time.Time{})
	e.fetch.downloadFn = nil
	if err := h.run(context.Background(), tasks.TriggerStart); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	if got := e.fetch.downloads[1].Validator; got != `"etag-part"` {
		t.Fatalf("continued with validator %q", got)
	}
	if s := e.source("st-resume"); s.State != SourcePresent || s.DownloadValidator != nil {
		t.Fatalf("source %+v", s)
	}
	if h.area("st-resume").Pending() {
		t.Fatal("not applied")
	}
}

// The import records the filtered copy it keeps: its size, and the bytes it
// added to the osm volume (none when an existing copy is reused).
func TestSteps_ImportRecordsTheFilteredCopy(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-filt", FeatureOSMData)
	if _, err := e.run(StepSourceFetch, StepInput{Area: a, Work: Work{Rev: 1}}); err != nil {
		t.Fatal(err)
	}
	e.pipe.importFn = func(_ context.Context, reg osm.Region, cfg osm.PipelineConfig) error {
		insertPOI(t, e.h.tx, reg.ID, 9_100_000+int64(len(e.pipe.imports)), 10.5, 46.7)
		return os.WriteFile(osm.FilteredPath(cfg.SourcePath), make([]byte, 3000), 0o644)
	}
	res, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}})
	if err != nil || res.Stats.FilteredBytes != 3000 || res.Stats.VolumeBytes[tasks.VolumeOSM] != 3000 {
		t.Fatalf("new copy: %+v %v", res.Stats, err)
	}
	res, err = e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}})
	if err != nil || res.Stats.FilteredBytes != 3000 || res.Stats.VolumeBytes != nil {
		t.Fatalf("reused copy: %+v %v", res.Stats, err)
	}
}

// The first enrichment of an area records the growth of the database; a
// later one (after a reimport) does not.
func TestSteps_FirstEnrichmentRecordsDatabaseGrowth(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-enr-db", FeatureOSMData)
	insertWayRegion(t, e.h.tx, "st-enr-db", 8_300_101)
	size := int64(1000)
	steps := NewSteps(StepsConfig{DB: e.h.tx, Dirs: e.dirs, Pipeline: e.pipe,
		DatabaseSize: func(context.Context) (int64, error) { size += 500; return size, nil }})
	res, err := steps.RunStep(context.Background(), StepOSMEnrich, StepInput{Area: a})
	if err != nil || res.Stats.DBBytes != 500 {
		t.Fatalf("first enrichment: %+v %v", res.Stats, err)
	}
	a.EnrichedGeneration = 1
	if res, err = steps.RunStep(context.Background(), StepOSMEnrich, StepInput{Area: a}); err != nil || res.Stats.DBBytes != 0 {
		t.Fatalf("later enrichment: %+v %v", res.Stats, err)
	}
}

// tileIDsOf returns the tile ids of cells.
func tileIDsOf(cells []Cell) []uint32 {
	out := make([]uint32, len(cells))
	for i, c := range cells {
		out[i] = graph.TileIDFromCoord(float64(c.Lat)+0.5, float64(c.Lon)+0.5)
	}
	return out
}

// writeStale writes a file of an earlier build for c below dir (every layer
// directory for a coverage cell) and returns its paths.
func writeStale(t *testing.T, dir string, c Cell) []string {
	t.Helper()
	name, _ := c.FileName()
	dirs := []string{dir}
	if c.Kind == KindCoverageTile {
		dirs = nil
		for _, l := range CoverageLayers {
			dirs = append(dirs, filepath.Join(dir, l))
		}
	}
	var paths []string
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, make([]byte, 64), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

// A requested tile the builder skipped for lack of data loses the file of an
// earlier build and is recorded empty; a tile the run wrote is untouched.
func TestSteps_SkippedRoutingTileLosesItsStaleFile(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-skip-tile", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	a.BBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 11.8, MaxLat: 46.9}
	skipped := Cell{Kind: KindRoutingTile, Lat: 46, Lon: 10}
	built := Cell{Kind: KindRoutingTile, Lat: 46, Lon: 11}
	stale := writeStale(t, e.dirs.Routing, skipped)
	e.tiles.cells = []Cell{built}
	e.tiles.skip = []Cell{skipped}
	if _, err := e.run(StepRoutingTiles, StepInput{Area: a}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale[0]); !os.IsNotExist(err) {
		t.Fatalf("stale tile stays: %v", err)
	}
	name, _ := built.FileName()
	if _, err := os.Stat(filepath.Join(e.dirs.Routing, name)); err != nil {
		t.Fatalf("built tile gone: %v", err)
	}
	rows, _ := ListArtifacts(context.Background(), e.h.tx, KindRoutingTile, nil)
	if rows["46_10"].State != ArtifactEmpty || rows["46_11"].State != ArtifactPresent {
		t.Fatalf("rows %+v", rows)
	}
}

func TestSteps_SkippedCoverageTileLosesItsStaleFiles(t *testing.T) {
	e := newStepEnv(t)
	a := e.h.addArea("st-skip-cov", FeatureOSMData, FeatureCoverage)
	a.BBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 11.8, MaxLat: 46.9}
	skipped := Cell{Kind: KindCoverageTile, Lat: 46, Lon: 10}
	stale := writeStale(t, e.dirs.Coverage, skipped)
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 11}}
	e.covSkip = []Cell{skipped}
	if _, err := e.run(StepCoverageBuild, StepInput{Area: a}); err != nil {
		t.Fatal(err)
	}
	for _, p := range stale {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("stale file %s stays: %v", p, err)
		}
	}
	rows, _ := ListArtifacts(context.Background(), e.h.tx, KindCoverageTile, nil)
	if rows["46_10"].State != ArtifactEmpty || rows["46_11"].State != ArtifactPresent {
		t.Fatalf("rows %+v", rows)
	}
}
