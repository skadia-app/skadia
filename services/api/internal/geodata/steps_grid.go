package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// maxFailedCellsListed bounds the cell ids a cells_failed error names.
const maxFailedCellsListed = 10

// cellOutcome is one cell's outcome of a grid downloader, in this package's
// terms.
type cellOutcome struct {
	cell    string
	outcome string // "downloaded", "skipped", "no_data", "failed"
	bytes   int64
	err     error
}

// missingCells returns the desired cells of kind for the area's bbox whose
// row is neither present nor empty.
func (s *steps) missingCells(ctx context.Context, kind CellKind, b BBox) ([]Cell, error) {
	cells := CellsFor(kind, b)
	ids := make([]string, len(cells))
	for i, c := range cells {
		ids[i] = c.ID()
	}
	rows, err := ListArtifacts(ctx, s.cfg.DB, kind, ids)
	if err != nil {
		return nil, err
	}
	var out []Cell
	for _, c := range cells {
		if r, ok := rows[c.ID()]; ok && (r.State == ArtifactPresent || r.State == ArtifactEmpty) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// recordDownloads writes the rows of a grid download: downloaded and found
// cells present, cells without data empty, failed cells failed with their
// error. After a stop the failed cells are not written (they were not tried
// to the end). It returns the result of the step and its error.
//
// The step asks only for cells whose row is neither present nor empty, so a
// cell the downloader found on disk ("skipped") is new to the area as much
// as a downloaded one: a run killed after the file was written left it
// without its row. Both count as added (and as written); only downloaded
// cells add bytes to the volume.
func (s *steps) recordDownloads(ctx context.Context, step StepID, kind CellKind, requested int, outs []cellOutcome, runErr error) (StepResult, error) {
	now := time.Now().UTC()
	origin := OriginDownload
	stoppedRun := ctx.Err() != nil
	var (
		arts       []Artifact
		failed     []string
		firstErr   error
		downloaded int
		added      int
		bytes      int64
	)
	for _, o := range outs {
		switch o.outcome {
		case "downloaded", "skipped":
			size := o.bytes
			arts = append(arts, Artifact{Kind: kind, Cell: o.cell, State: ArtifactPresent, Origin: &origin, BuiltAt: &now, SizeBytes: &size})
			added++
			if o.outcome == "downloaded" {
				downloaded++
				bytes += o.bytes
			}
		case "no_data":
			arts = append(arts, Artifact{Kind: kind, Cell: o.cell, State: ArtifactEmpty, Origin: &origin, BuiltAt: &now})
		default:
			if stoppedRun {
				continue
			}
			failed = append(failed, o.cell)
			if firstErr == nil {
				firstErr = o.err
			}
			msg := "failed"
			if o.err != nil {
				msg = o.err.Error()
			}
			arts = append(arts, Artifact{Kind: kind, Cell: o.cell, State: ArtifactFailed, Origin: &origin,
				Error: &ErrorInfo{Code: CodeCellsFailed, Message: msg, At: &now}})
		}
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	res := StepResult{Wrote: added > 0, Stats: StepStats{Cells: requested}}
	if kind == KindDEMCell {
		res.CellsAdded = added
	}
	if bytes > 0 {
		res.Stats.VolumeBytes = map[string]int64{kindVolume(kind): bytes}
	}
	if err := UpsertArtifacts(rctx, s.cfg.DB, arts); err != nil {
		return res, fmt.Errorf("record %s cells: %w", kind, err)
	}
	slog.Info("geodata: cells downloaded", "step", step, "requested", requested, "downloaded", downloaded,
		"found", added-downloaded, "failed", len(failed))
	switch {
	case stoppedRun:
		return res, stopped(ctx)
	case runErr != nil:
		return res, &StepError{Code: CodeStepFailed, Params: map[string]any{"step": string(step)}, Message: runErr.Error(), Err: runErr}
	case len(failed) > 0:
		params := map[string]any{"kind": string(kind), "failed": len(failed), "cells": failed[:min(len(failed), maxFailedCellsListed)]}
		msg := fmt.Sprintf("%d of %d cells failed", len(failed), requested)
		if firstErr != nil {
			params["error"] = firstErr.Error()
			msg += ": " + firstErr.Error()
		}
		return res, &StepError{Code: CodeCellsFailed, Params: params, Message: msg, Err: firstErr}
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// Step 4: dem_download
// ---------------------------------------------------------------------------

// demDownload downloads the elevation cells of the bbox that are neither
// present nor empty. The downloader's own disk check is skipped: the run
// checked the plan. Cells added make routing_tiles rebuild.
func (s *steps) demDownload(ctx context.Context, in StepInput) (StepResult, error) {
	if s.cfg.Dirs.DEM == "" {
		return StepResult{}, volumeMissing(tasks.VolumeDEM)
	}
	cells, err := s.missingCells(ctx, KindDEMCell, in.Area.BBox)
	if err != nil {
		return StepResult{}, err
	}
	if len(cells) == 0 {
		return StepResult{NoWork: true}, nil
	}
	hgt := make([]dem.HGTCell, len(cells))
	for i, c := range cells {
		hgt[i] = dem.HGTCell{Lat: c.Lat, Lon: c.Lon}
	}
	cfg := dem.DefaultGLO30(s.cfg.Dirs.DEM)
	cfg.SkipDiskCheck = true
	cfg.Client = s.cfg.DEMClient
	prog := newStepProgress(in.Reporter)
	results, runErr := s.cfg.DownloadDEM(ctx, cfg, hgt, prog.report)
	if runErr != nil && results == nil && ctx.Err() == nil {
		return StepResult{}, &StepError{Code: CodeStepFailed, Params: map[string]any{"step": string(StepDEMDownload)}, Message: runErr.Error(), Err: runErr}
	}
	outs := make([]cellOutcome, 0, len(results))
	for _, r := range results {
		c := Cell{Kind: KindDEMCell, Lat: r.Cell.Lat, Lon: r.Cell.Lon}
		outs = append(outs, cellOutcome{cell: c.ID(), outcome: string(r.Outcome), bytes: r.Bytes, err: r.Err})
	}
	if ctx.Err() == nil {
		runErr = nil // the outcomes carry the failures
	}
	res, err := s.recordDownloads(ctx, StepDEMDownload, KindDEMCell, len(cells), outs, runErr)
	if res.CellsAdded > 0 {
		s.reload(ctx, ReloadElevation)
	}
	return res, err
}

// ---------------------------------------------------------------------------
// Build steps: shared bookkeeping
// ---------------------------------------------------------------------------

// cellBytes returns the bytes of the present cells among ids.
func (s *steps) cellBytes(kind CellKind, ids []string) int64 {
	inv, err := scanCells(s.cfg.Dirs, kind, ids)
	if err != nil {
		return 0
	}
	var n int64
	for _, c := range inv.Cells[kind] {
		n += c.SizeBytes
	}
	return n
}

// scanCells is ScanInventory for the given cells of one kind. A missing
// directory leaves the kind out of the result (see ScanInventory).
func scanCells(d Dirs, kind CellKind, ids []string) (Inventory, error) {
	inv := Inventory{Cells: map[CellKind]map[string]InventoryCell{}, Scanned: map[CellKind][]string{}}
	dir, ok := d.KindDir(kind)
	if !ok {
		return inv, nil
	}
	exists, err := kindDirExists(kind, dir)
	if err != nil {
		return Inventory{}, err
	}
	if !exists {
		slog.Warn("geodata: grid directory missing, its cells are not scanned", "kind", kind, "dir", dir)
		return inv, nil
	}
	cells, err := statCells(kind, dir, ids)
	if err != nil {
		return Inventory{}, err
	}
	inv.Cells[kind], inv.Scanned[kind], inv.Kinds = cells, slices.Clone(ids), []CellKind{kind}
	return inv, nil
}

// recordCells records the cells of a build that succeeded: the cells with
// files present, the others empty (the builder was asked for them and found
// no data). It returns the bytes of the present cells and the cells recorded
// (none when the kind's directory is missing).
func (s *steps) recordCells(ctx context.Context, kind CellKind, ids []string) (int64, []string, error) {
	inv, err := scanCells(s.cfg.Dirs, kind, ids)
	if err != nil {
		return 0, nil, err
	}
	if !slices.Contains(inv.Kinds, kind) {
		return 0, nil, nil
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if err := RecordInventory(rctx, s.cfg.DB, inv, OriginBuild); err != nil {
		return 0, nil, err
	}
	now := time.Now().UTC()
	origin := OriginBuild
	var (
		empty []Artifact
		bytes int64
	)
	for _, c := range inv.Cells[kind] {
		bytes += c.SizeBytes
	}
	for _, id := range ids {
		if _, ok := inv.Cells[kind][id]; ok {
			continue
		}
		empty = append(empty, Artifact{Kind: kind, Cell: id, State: ArtifactEmpty, Origin: &origin, BuiltAt: &now})
	}
	if err := UpsertArtifacts(rctx, s.cfg.DB, empty); err != nil {
		return bytes, nil, fmt.Errorf("record empty %s cells: %w", kind, err)
	}
	return bytes, ids, nil
}

// skippedTiles collects the tiles a builder reports as skipped because they
// have no data. It is safe for the builder to call it from any goroutine.
type skippedTiles struct {
	mu  sync.Mutex
	ids []uint32
}

func (k *skippedTiles) add(ids []uint32) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ids = append(k.ids, ids...)
}

// removeSkipped deletes the files an earlier build left for the cells of
// ids whose tile the builder skipped for lack of data, so that recordCells
// finds them absent and records them empty instead of treating a stale file
// as current. A skipped tile was not written by this run. Deletion uses the
// path checks of the cleanup (deleteCellFiles).
func (s *steps) removeSkipped(ctx context.Context, kind CellKind, ids []string, skipped *skippedTiles) error {
	skipped.mu.Lock()
	tiles := slices.Clone(skipped.ids)
	skipped.mu.Unlock()
	if len(tiles) == 0 {
		return nil
	}
	dir, ok := s.cfg.Dirs.KindDir(kind)
	if !ok || dir == "" {
		return nil
	}
	tileOf, err := tileIDs(kind, ids)
	if err != nil {
		return err
	}
	var errs []error
	for i, t := range tileOf {
		if !slices.Contains(tiles, t) {
			continue
		}
		c, err := ParseCell(kind, ids[i])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := deleteCellFiles(ctx, dir, c); err != nil {
			errs = append(errs, fmt.Errorf("remove stale %s %s: %w", kind, ids[i], err))
		}
	}
	return errors.Join(errs...)
}

// storeVersions stores the input versions of cells just recorded: what they
// were built from. It runs after the cells' rows were written (a row that
// turns present loses its version in RecordInventory) and, for routing
// tiles, after the coverage cells of the run were recorded (their built_at
// is part of the tile version).
func (s *steps) storeVersions(ctx context.Context, kind CellKind, ids []string, areas []Area) error {
	if len(ids) == 0 {
		return nil
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	vers, err := InputVersions(rctx, s.cfg.DB, s.versionEnv(Policy{}), kind, ids, areas)
	if err != nil {
		return fmt.Errorf("input versions of %s cells: %w", kind, err)
	}
	return SetInputVersions(rctx, s.cfg.DB, kind, vers)
}

// versionEnv is what the input versions of the cells read besides the
// database, in the segment mode of p.
func (s *steps) versionEnv(p Policy) VersionEnv {
	return p.VersionEnv(s.cfg.Segments.SegmentVersionEnv(s.cfg.Dirs, BRouterModeDownload))
}

// VersionEnv returns the environment of the input versions these steps
// store (download mode; Policy.VersionEnv sets the run's mode). The run, the
// work preview and the monthly rebuild compare the stored cells with it.
func (s *Steps) VersionEnv() VersionEnv { return s.s.versionEnv(Policy{}) }

// cellsToBuild returns the cells of kind in the area's bbox that the build
// step builds (StepCellScope), and all areas (the input of the versions),
// the area itself as the run sees it. With the rebuild op every cell is
// built (an admin asked for it); otherwise the missing, failed and outdated
// ones: a cell another area's run already built from the current inputs is
// not built again.
func (s *steps) cellsToBuild(ctx context.Context, step StepID, kind CellKind, in StepInput) ([]string, []Area, error) {
	areas, err := ListAreas(ctx, s.cfg.DB)
	if err != nil {
		return nil, nil, stoppedOr(ctx, err)
	}
	// The reconciler's copy carries the generations of earlier steps.
	if i := slices.IndexFunc(areas, func(x Area) bool { return x.ID == in.Area.ID }); i >= 0 {
		areas[i] = in.Area
	} else {
		areas = append(areas, in.Area)
	}
	ids := CellIDsFor(kind, in.Area.BBox)
	if StepCellScope(step, in.Work, in.Area, in.Policy).All {
		return ids, areas, nil
	}
	st, err := CellsToBuild(ctx, s.cfg.DB, s.versionEnv(in.Policy), kind, ids, areas)
	if err != nil {
		return nil, nil, stoppedOr(ctx, err)
	}
	return st.All(), areas, nil
}

// stoppedOr returns the stop of a step whose context ended, else err.
func stoppedOr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return stopped(ctx)
	}
	return err
}

// noCellsToBuild is the result of a build step that found every cell
// current. The step still counts as done when the area's feature was not
// built from its current import (the cells are current because another
// area's run built them since), so that the area records the generation.
func noCellsToBuild(a Area, f Feature) StepResult {
	if a.DerivedGeneration[f] < a.OSMGeneration {
		return StepResult{}
	}
	return StepResult{NoWork: true}
}

// tileIDs returns the routing tile ids of cells of a 1° kind.
func tileIDs(kind CellKind, ids []string) ([]uint32, error) {
	out := make([]uint32, len(ids))
	for i, id := range ids {
		c, err := ParseCell(kind, id)
		if err != nil {
			return nil, err
		}
		out[i] = graph.TileIDFromCoord(float64(c.Lat)+0.5, float64(c.Lon)+0.5)
	}
	return out, nil
}

// cellsBBox returns the box covering the cells of a kind.
func cellsBBox(kind CellKind, ids []string) (BBox, error) {
	var b BBox
	for i, id := range ids {
		c, err := ParseCell(kind, id)
		if err != nil {
			return BBox{}, err
		}
		cb := c.BBox()
		if i == 0 {
			b = cb
			continue
		}
		b = BBox{MinLon: min(b.MinLon, cb.MinLon), MinLat: min(b.MinLat, cb.MinLat),
			MaxLon: max(b.MaxLon, cb.MaxLon), MaxLat: max(b.MaxLat, cb.MaxLat)}
	}
	return b, nil
}

// buildResult returns the result of a build step from the bytes before and
// after it.
func buildResult(kind CellKind, cells int, before, after int64) StepResult {
	res := StepResult{Wrote: true, Stats: StepStats{Cells: cells}}
	if after > before {
		res.Stats.VolumeBytes = map[string]int64{kindVolume(kind): after - before}
	}
	return res
}

// ---------------------------------------------------------------------------
// Step 6: coverage_build
// ---------------------------------------------------------------------------

// coverageBuild builds the coverage cells of the area's bbox that are
// missing, failed or outdated (all of them with the rebuild op), and stores
// what each was built from. A continued build keeps the cells written since
// the step first began. Afterwards the coverage reload hooks of this process
// run once; they re-open the coverage handle (routing_tiles needs it), so a
// failing hook fails the step. Without reload hooks the step re-opens the
// handle itself.
func (s *steps) coverageBuild(ctx context.Context, in StepInput) (StepResult, error) {
	if s.cfg.Dirs.Coverage == "" {
		return StepResult{}, volumeMissing(tasks.VolumeCoverage)
	}
	ids, areas, err := s.cellsToBuild(ctx, StepCoverageBuild, KindCoverageTile, in)
	if err != nil {
		return StepResult{}, err
	}
	if len(ids) == 0 {
		return noCellsToBuild(in.Area, FeatureCoverage), nil
	}
	tiles, err := tileIDs(KindCoverageTile, ids)
	if err != nil {
		return StepResult{}, err
	}
	box, err := cellsBBox(KindCoverageTile, ids)
	if err != nil {
		return StepResult{}, err
	}
	ll := box.LatLon()
	before := s.cellBytes(KindCoverageTile, ids)
	prog := newStepProgress(in.Reporter)
	var skipped skippedTiles
	err = s.cfg.BuildCoverage(ctx, coverage.BuildCoverageOptions{
		BaseDir: s.cfg.Dirs.Coverage, BBox: &ll, Cells: tiles, Skipped: skipped.add, Workers: s.cfg.CoverageWorkers,
		KeepNewerThan: in.Attempt.StepStarted[string(StepCoverageBuild)],
	}, prog.report)
	// A stop is checked also after a build that returned nil: a builder
	// that missed the cancellation may have ended early, and the step must
	// not count as done. A continued attempt keeps the complete cells.
	if ctx.Err() != nil {
		return StepResult{}, stopped(ctx)
	}
	if err != nil {
		return StepResult{}, &StepError{Code: CodeCoverageFailed, Message: err.Error(), Err: err}
	}
	if err := s.removeSkipped(ctx, KindCoverageTile, ids, &skipped); err != nil {
		return StepResult{}, err
	}
	after, recorded, err := s.recordCells(ctx, KindCoverageTile, ids)
	if err != nil {
		return StepResult{}, err
	}
	res := buildResult(KindCoverageTile, len(ids), before, after)
	if err := s.storeVersions(ctx, KindCoverageTile, recorded, areas); err != nil {
		return res, err
	}
	var rerr error
	switch {
	case s.cfg.Reload != nil:
		rerr = s.cfg.Reload(ctx, ReloadCoverage)
	case s.cfg.Coverage != nil:
		_, rerr = s.cfg.Coverage.Reload()
	}
	if rerr != nil {
		return res, &StepError{Code: CodeCoverageFailed, Message: "reload coverage grids: " + rerr.Error(), Err: rerr}
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// Step 7: routing_tiles
// ---------------------------------------------------------------------------

// routingTiles builds the routing tiles of the area's bbox that are
// missing, failed or outdated (all of them with the rebuild op), exactly
// those cells, and stores what each was built from. A tile's version holds
// the map data of every area around it, its elevation cells and its coverage
// cell, so a tile on the edge of the bbox that a neighbouring area built
// without this area's ways is outdated and rebuilt. It refuses to start
// when the coverage grids are not loaded (tiles would carry zero landscape
// weights). Existing tiles are replaced (force); a continued build keeps the
// tiles written since the step first began. The landmark preprocessing is
// left to the run's landmark phase, once after all areas. The builder
// reloads this process's tile reader, which is the only routing reload hook,
// so the step runs no routing hook of its own; other processes reload on the
// version bump.
func (s *steps) routingTiles(ctx context.Context, in StepInput) (StepResult, error) {
	if s.cfg.Tiles == nil {
		return StepResult{}, unavailable(StepRoutingTiles, "routing tile builder")
	}
	if s.cfg.Dirs.Routing == "" {
		return StepResult{}, volumeMissing(tasks.VolumeRouting)
	}
	if s.cfg.Coverage == nil || !s.cfg.Coverage.Loaded() {
		return StepResult{}, coverageNotLoaded()
	}
	ids, areas, err := s.cellsToBuild(ctx, StepRoutingTiles, KindRoutingTile, in)
	if err != nil {
		return StepResult{}, err
	}
	if len(ids) == 0 {
		return noCellsToBuild(in.Area, FeatureRoutingBadRouter), nil
	}
	tiles, err := tileIDs(KindRoutingTile, ids)
	if err != nil {
		return StepResult{}, err
	}
	var hgtDirs []string
	if s.cfg.Dirs.DEM != "" {
		hgtDirs = dem.HGTDirsForConfig(s.cfg.Dirs.DEM)
	}
	before := s.cellBytes(KindRoutingTile, ids)
	prog := newStepProgress(in.Reporter)
	began := time.Now()
	var skipped skippedTiles
	err = s.cfg.Tiles.RebuildTilesOpts(ctx, s.cfg.Pool, routing.RebuildOptions{
		TileDir: s.cfg.Dirs.Routing, CacheBytes: s.cfg.TileCacheBytes, HGTDirs: hgtDirs,
		Workers: s.cfg.TileWorkers, Cells: tiles, Skipped: skipped.add,
		Force:           true,
		KeepNewerThan:   in.Attempt.StepStarted[string(StepRoutingTiles)],
		RequireCoverage: true,
		SkipLandmarks:   true,
		Progress: func(_ uint32, _ string, pct int) {
			if pct > 0 {
				prog.report(int64(pct), 100)
			}
		},
	})
	switch {
	case ctx.Err() != nil:
		// Also after a nil return: a stopped build must not count as done.
		return StepResult{}, stopped(ctx)
	case err == nil:
	case errors.Is(err, routing.ErrCoverageNotLoaded):
		return StepResult{}, coverageNotLoaded()
	case errors.Is(err, routing.ErrRebuildInProgress):
		return StepResult{}, &StepError{Code: CodeRebuildInProgress, Message: err.Error(), Err: err}
	default:
		// Tiles written before the failure have no landmark sections yet:
		// reporting them makes the run's landmark phase run.
		res := StepResult{Wrote: s.tilesWrittenSince(ids, began)}
		return res, &StepError{Code: CodeRoutingTilesFailed, Message: err.Error(), Err: err}
	}
	if err := s.removeSkipped(ctx, KindRoutingTile, ids, &skipped); err != nil {
		return StepResult{}, err
	}
	after, recorded, err := s.recordCells(ctx, KindRoutingTile, ids)
	if err != nil {
		return StepResult{}, err
	}
	res := buildResult(KindRoutingTile, len(ids), before, after)
	if err := s.storeVersions(ctx, KindRoutingTile, recorded, areas); err != nil {
		return res, err
	}
	return res, nil
}

// tilesWrittenSince reports whether a tile of cells was written at or after
// t.
func (s *steps) tilesWrittenSince(ids []string, t time.Time) bool {
	for _, id := range ids {
		c, err := ParseCell(KindRoutingTile, id)
		if err != nil {
			continue
		}
		name, _ := c.FileName()
		if fi, err := os.Stat(filepath.Join(s.cfg.Dirs.Routing, name)); err == nil && !fi.ModTime().Before(t) {
			return true
		}
	}
	return false
}

func coverageNotLoaded() error {
	return &StepError{Code: CodeCoverageNotLoaded,
		Message: "coverage grids are not loaded; routing tiles would carry no landscape weights"}
}
