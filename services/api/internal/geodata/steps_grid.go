package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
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
// Step 5: brouter_segments
// ---------------------------------------------------------------------------

// brouterSegments downloads the 5° segments of the bbox that are neither
// present nor empty; a segment the server does not have becomes empty.
func (s *steps) brouterSegments(ctx context.Context, in StepInput) (StepResult, error) {
	if s.cfg.Dirs.BRouter == "" {
		return StepResult{}, volumeMissing(tasks.VolumeBRouter)
	}
	cells, err := s.missingCells(ctx, KindBRouterSegment, in.Area.BBox)
	if err != nil {
		return StepResult{}, err
	}
	if len(cells) == 0 {
		return StepResult{NoWork: true}, nil
	}
	ids := make([]string, len(cells))
	for i, c := range cells {
		ids[i] = c.ID()
	}
	prog := newStepProgress(in.Reporter)
	results, runErr := s.cfg.DownloadSegments(ctx, ids, s.cfg.Dirs.BRouter, osm.SegmentDownloadOptions{
		Client:   s.cfg.SegmentClient,
		Progress: func(done, total int) { prog.report(int64(done), int64(total)) },
	})
	if runErr != nil && results == nil && ctx.Err() == nil {
		return StepResult{}, &StepError{Code: CodeStepFailed, Params: map[string]any{"step": string(StepBRouterSegments)}, Message: runErr.Error(), Err: runErr}
	}
	outs := make([]cellOutcome, 0, len(results))
	for _, r := range results {
		outs = append(outs, cellOutcome{cell: r.Tile, outcome: string(r.Outcome), bytes: r.Bytes, err: r.Err})
	}
	if ctx.Err() == nil {
		runErr = nil
	}
	return s.recordDownloads(ctx, StepBRouterSegments, KindBRouterSegment, len(cells), outs, runErr)
}

// ---------------------------------------------------------------------------
// Build steps: shared bookkeeping
// ---------------------------------------------------------------------------

// scanBytes returns the bytes of the present cells of kind in the bbox.
func (s *steps) scanBytes(kind CellKind, b BBox) int64 {
	inv, err := ScanInventory(s.cfg.Dirs, ScanScope{Kinds: []CellKind{kind}, BBox: &b})
	if err != nil {
		return 0
	}
	var n int64
	for _, c := range inv.Cells[kind] {
		n += c.SizeBytes
	}
	return n
}

// recordBuild records the cells of a build that succeeded for the bbox: the
// cells with files present, the desired cells without one empty (the builder
// was asked for them and found no data). It returns the bytes of the present
// cells.
func (s *steps) recordBuild(ctx context.Context, kind CellKind, b BBox) (int64, error) {
	inv, err := ScanInventory(s.cfg.Dirs, ScanScope{Kinds: []CellKind{kind}, BBox: &b})
	if err != nil {
		return 0, err
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if err := RecordInventory(rctx, s.cfg.DB, inv, OriginBuild); err != nil {
		return 0, err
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
	for _, id := range inv.Scanned[kind] {
		if _, ok := inv.Cells[kind][id]; ok {
			continue
		}
		empty = append(empty, Artifact{Kind: kind, Cell: id, State: ArtifactEmpty, Origin: &origin, BuiltAt: &now})
	}
	if err := UpsertArtifacts(rctx, s.cfg.DB, empty); err != nil {
		return bytes, fmt.Errorf("record empty %s cells: %w", kind, err)
	}
	return bytes, nil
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

// coverageBuild builds the coverage grids of the bbox. A continued build
// keeps the cells written since the step first began. Afterwards the
// coverage reload hooks of this process run once; they re-open the coverage
// handle (routing_tiles needs it), so a failing hook fails the step. Without
// reload hooks the step re-opens the handle itself.
func (s *steps) coverageBuild(ctx context.Context, in StepInput) (StepResult, error) {
	if s.cfg.Dirs.Coverage == "" {
		return StepResult{}, volumeMissing(tasks.VolumeCoverage)
	}
	b := in.Area.BBox
	ll := b.LatLon()
	cells := len(CellsFor(KindCoverageTile, b))
	before := s.scanBytes(KindCoverageTile, b)
	prog := newStepProgress(in.Reporter)
	err := s.cfg.BuildCoverage(ctx, coverage.BuildCoverageOptions{
		BaseDir: s.cfg.Dirs.Coverage, BBox: &ll, Workers: s.cfg.CoverageWorkers,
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
	after, err := s.recordBuild(ctx, KindCoverageTile, b)
	if err != nil {
		return StepResult{}, err
	}
	res := buildResult(KindCoverageTile, cells, before, after)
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

// routingTiles builds the routing tiles of the bbox. It refuses to start
// when the coverage grids are not loaded (tiles would carry zero landscape
// weights). Existing tiles of the bbox are always rebuilt (force): the step
// runs because the data under them changed (new OSM data, new elevation
// cells, a rebuild), and a tile on the edge of the bbox may have been built
// for a neighbouring area, or before the area's map data was removed and
// imported again, without this area's ways. A continued build keeps the
// tiles written since the step first began. The builder reloads this
// process's tile reader, which is the only routing reload hook, so the step
// runs no routing hook of its own; other processes reload on the version
// bump.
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
	a := in.Area
	b := a.BBox
	var hgtDirs []string
	if s.cfg.Dirs.DEM != "" {
		hgtDirs = dem.HGTDirsForConfig(s.cfg.Dirs.DEM)
	}
	cells := len(CellsFor(KindRoutingTile, b))
	before := s.scanBytes(KindRoutingTile, b)
	prog := newStepProgress(in.Reporter)
	err := s.cfg.Tiles.RebuildTilesOpts(ctx, s.cfg.Pool, routing.RebuildOptions{
		TileDir: s.cfg.Dirs.Routing, CacheBytes: s.cfg.TileCacheBytes, HGTDirs: hgtDirs,
		Workers: s.cfg.TileWorkers, FilterBBox: b.LonLat(),
		Force:           true,
		KeepNewerThan:   in.Attempt.StepStarted[string(StepRoutingTiles)],
		RequireCoverage: true,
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
		return StepResult{}, &StepError{Code: CodeRoutingTilesFailed, Message: err.Error(), Err: err}
	}
	after, err := s.recordBuild(ctx, KindRoutingTile, b)
	if err != nil {
		return StepResult{}, err
	}
	return buildResult(KindRoutingTile, cells, before, after), nil
}

func coverageNotLoaded() error {
	return &StepError{Code: CodeCoverageNotLoaded,
		Message: "coverage grids are not loaded; routing tiles would carry no landscape weights"}
}
