package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Step 5: brouter_segments
// ---------------------------------------------------------------------------

// SegmentStepConfig configures how step 5 makes the area's 5° segments. The
// mode (download or build) is the run's policy (StepInput.Policy), read once
// at the start of the run like every has-work decision.
type SegmentStepConfig struct {
	// ProfilesDir holds lookups.dat and the build profiles
	// (BROUTER_PROFILES_DIR). Build mode builds with them; download mode
	// accepts only segments matching the lookup version of lookups.dat.
	ProfilesDir string
	// Jar is the builder's jar; "" = osm.BRouterJarPath.
	Jar string
	// Build builds one cell; nil = osm.BuildSegmentCell (test seam).
	Build func(ctx context.Context, b osm.SegmentCellBuild) (osm.SegmentCellResult, error)
}

// SegmentVersionEnv returns the VersionEnv of segment versions for this
// configuration, data directories and mode.
func (c SegmentStepConfig) SegmentVersionEnv(dirs Dirs, mode string) VersionEnv {
	jar := c.Jar
	if jar == "" {
		jar = osm.BRouterJarPath
	}
	return VersionEnv{Dirs: dirs, ProfilesDir: c.ProfilesDir, BRouterJar: jar, Mode: mode}
}

// brouterSegments makes the 5° segments of the area's bbox: downloaded from
// upstream or, in build mode, built from the map data of the areas.
func (s *steps) brouterSegments(ctx context.Context, in StepInput) (StepResult, error) {
	if s.cfg.Dirs.BRouter == "" {
		return StepResult{}, volumeMissing(tasks.VolumeBRouter)
	}
	if in.Policy.BuildsSegments() {
		return s.buildSegments(ctx, in)
	}
	return s.downloadSegments(ctx, in)
}

// ---------------------------------------------------------------------------
// Build mode requires map data
// ---------------------------------------------------------------------------

// SegmentModeRequires returns the features routing_brouter needs besides
// its own requirements in the given segment mode: osm_data in build mode
// (the segments are built from it), none in download mode.
func SegmentModeRequires(mode string) []Feature {
	if mode == BRouterModeBuild {
		return []Feature{FeatureOSMData}
	}
	return nil
}

// WithSegmentModeRequirements returns fs plus, when fs has routing_brouter,
// what SegmentModeRequires(mode) adds (with its own requirements), in
// canonical order. The area dialog adds these features in build mode.
func WithSegmentModeRequirements(fs []Feature, mode string) []Feature {
	if !slices.Contains(fs, FeatureRoutingBRouter) {
		return WithRequirements(fs)
	}
	return WithRequirements(append(slices.Clone(fs), SegmentModeRequires(mode)...))
}

// CheckSegmentMode returns a *FeatureError (CodeRequirementMissing) when fs
// has routing_brouter without a feature the segment mode needs.
func CheckSegmentMode(fs []Feature, mode string) error {
	if !slices.Contains(fs, FeatureRoutingBRouter) {
		return nil
	}
	for _, r := range SegmentModeRequires(mode) {
		if !slices.Contains(fs, r) {
			return &FeatureError{Code: CodeRequirementMissing, Feature: FeatureRoutingBRouter, Requires: r}
		}
	}
	return nil
}

// SegmentBuildProfile reports whether the routing profile name (without
// .brf) is one the segment build reads (segmentProfileFiles). Its content
// is part of every built segment's input version: replacing it makes the
// built segments outdated, removing it breaks the build.
func SegmentBuildProfile(name string) bool {
	return slices.Contains(segmentProfileFiles, name+".brf")
}

// SegmentBuildProfiles returns the routing profile names (without .brf) the
// segment build reads.
func SegmentBuildProfiles() []string {
	var out []string
	for _, f := range segmentProfileFiles {
		if name, ok := strings.CutSuffix(f, ".brf"); ok {
			out = append(out, name)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Download mode
// ---------------------------------------------------------------------------

// segmentDownloadPrefix starts the input version of a downloaded segment:
// the upstream validator as JSON. A build version (hex) never has it.
const segmentDownloadPrefix = "download:"

// segmentDownloadVersion returns the input version of a downloaded segment.
func segmentDownloadVersion(v httpfetch.Validator) string {
	b, _ := json.Marshal(v) // two strings: cannot fail
	return segmentDownloadPrefix + string(b)
}

// storedValidator returns the upstream validator of a stored input version;
// zero for a version that is none (a build, adopted cells, no version).
func storedValidator(version *string) httpfetch.Validator {
	var v httpfetch.Validator
	if version == nil || !strings.HasPrefix(*version, segmentDownloadPrefix) {
		return v
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(*version, segmentDownloadPrefix)), &v); err != nil {
		return httpfetch.Validator{}
	}
	return v
}

// builtSegment reports whether a present segment row was not downloaded: a
// local build (origin build, or an input version that is not a download
// version). Adopted rows without a version are not: their file came from
// upstream.
func builtSegment(r Artifact) bool {
	if r.Origin != nil && *r.Origin == OriginBuild {
		return true
	}
	return r.InputVersion != nil && !strings.HasPrefix(*r.InputVersion, segmentDownloadPrefix)
}

// downloadSegments downloads the segments of the bbox that have no row or
// failed. In a pass that checks upstream it also asks about the present
// ones with their stored validator (unchanged ones stay, changed ones are
// replaced atomically) and asks again for empty ones; the admin's rebuild
// downloads every segment again. A present segment built here (builtSegment,
// left from build mode) is downloaded in every pass without a condition: a
// conditional request would send the local build's time and keep it while
// upstream is older. The validator of each download is stored as the cell's
// input version.
//
// With in.Cells it downloads exactly these cells; the downloader sends no
// condition for a present file the router cannot read.
func (s *steps) downloadSegments(ctx context.Context, in StepInput) (StepResult, error) {
	ids := in.Cells
	if ids == nil {
		ids = CellIDsFor(KindBRouterSegment, in.Area.BBox)
	}
	rows, err := ListArtifacts(ctx, s.cfg.DB, KindBRouterSegment, ids)
	if err != nil {
		return StepResult{}, err
	}
	forced := in.Work.HasOp(OpRebuild)
	check := StepCellScope(StepBRouterSegments, in.Work, in.Area, in.Policy).CheckUpstream
	var (
		tiles      []string
		replace    []string // built here: downloaded without a condition
		validators map[string]httpfetch.Validator
	)
	for _, id := range ids {
		r, ok := rows[id]
		switch {
		case !ok || r.State == ArtifactFailed || in.Cells != nil:
			tiles = append(tiles, id)
		case r.State == ArtifactPresent && builtSegment(r):
			if forced {
				tiles = append(tiles, id) // one call replaces every cell
			} else {
				replace = append(replace, id)
			}
		case check && r.State == ArtifactPresent:
			tiles = append(tiles, id)
			if validators == nil {
				validators = map[string]httpfetch.Validator{}
			}
			validators[id] = storedValidator(r.InputVersion)
		case check: // empty: upstream may have the cell now
			tiles = append(tiles, id)
		}
	}
	if len(tiles)+len(replace) == 0 {
		return StepResult{NoWork: true}, nil
	}
	profiles := s.cfg.Segments.ProfilesDir
	opts := osm.SegmentDownloadOptions{ProfilesDir: profiles, Client: s.cfg.SegmentClient, Replace: forced}
	if !forced {
		opts.Check = validators
	}
	// Replace applies to a whole call: the cells built here go in a second
	// one. Progress counts both.
	type call struct {
		tiles []string
		opts  osm.SegmentDownloadOptions
	}
	var calls []call
	if len(tiles) > 0 {
		calls = append(calls, call{tiles, opts})
	}
	if len(replace) > 0 {
		calls = append(calls, call{replace, osm.SegmentDownloadOptions{ProfilesDir: profiles, Client: s.cfg.SegmentClient, Replace: true}})
	}
	total := int64(len(tiles) + len(replace))
	prog := newStepProgress(in.Reporter)
	var (
		results []osm.SegmentOutcome
		runErr  error
		offset  int64
		failed  int // calls that failed as a whole
	)
	for _, c := range calls {
		if ctx.Err() != nil {
			break
		}
		base := offset
		c.opts.Progress = func(done, _ int) { prog.report(base+int64(done), total) }
		out, err := s.cfg.DownloadSegments(ctx, c.tiles, s.cfg.Dirs.BRouter, c.opts)
		if err != nil && out == nil && ctx.Err() == nil {
			// The call failed as a whole: its cells failed.
			failed++
			for _, id := range c.tiles {
				out = append(out, osm.SegmentOutcome{Tile: id, Outcome: osm.CellFailed, Err: err})
			}
		}
		if err != nil {
			runErr = err
		}
		results = append(results, out...)
		offset += int64(len(c.tiles))
	}
	if failed == len(calls) && runErr != nil && ctx.Err() == nil {
		return StepResult{}, &StepError{Code: CodeStepFailed, Params: map[string]any{"step": string(StepBRouterSegments)}, Message: runErr.Error(), Err: runErr}
	}
	if ctx.Err() == nil {
		runErr = nil // the outcomes carry the failures
	}

	now := time.Now().UTC()
	origin := OriginDownload
	rec := segmentRecord{requested: int(total), versions: map[string]string{}}
	for _, o := range results {
		prev, had := rows[o.Tile]
		wasPresent := had && prev.State == ArtifactPresent
		switch o.Outcome {
		case osm.CellDownloaded:
			size := o.Bytes
			rec.arts = append(rec.arts, Artifact{Kind: KindBRouterSegment, Cell: o.Tile, State: ArtifactPresent, Origin: &origin, BuiltAt: &now, SizeBytes: &size})
			rec.versions[o.Tile] = segmentDownloadVersion(o.Validator)
			rec.wrote = true
			rec.bytes += o.Bytes - prevSize(prev, wasPresent)
		case osm.CellSkipped:
			if o.Changed {
				// Another writer's segment: the row keeps its origin, so a
				// local build stays one.
				rowOrigin := origin
				if had && prev.Origin != nil {
					rowOrigin = *prev.Origin
				}
				rec.arts = append(rec.arts, changedSegmentRow(o.Tile, rowOrigin, o.Bytes, now))
				rec.wrote = true
				rec.bytes += o.Bytes - prevSize(prev, wasPresent)
				continue
			}
			// Found on disk without a row (a run killed after the file was
			// written): new to the area, no validator known.
			size := o.Bytes
			rec.arts = append(rec.arts, Artifact{Kind: KindBRouterSegment, Cell: o.Tile, State: ArtifactPresent, Origin: &origin, BuiltAt: &now, SizeBytes: &size})
			rec.wrote = true
		case osm.CellNotModified:
			if !o.Validator.IsZero() {
				if v := segmentDownloadVersion(o.Validator); prev.InputVersion == nil || *prev.InputVersion != v {
					rec.versions[o.Tile] = v
				}
			}
			rec.unchanged++
		case osm.CellNoData:
			if o.Bytes > 0 {
				// The downloader verified a retained local file. Adopt it when no
				// present row exists; an outdated row cannot prove file presence.
				if !wasPresent {
					rec.wrote = true
					size := o.Bytes
					rec.arts = append(rec.arts, Artifact{Kind: KindBRouterSegment, Cell: o.Tile, State: ArtifactPresent, Origin: &origin, BuiltAt: &now, SizeBytes: &size})
				}
				slog.Warn("geodata: upstream has no segment for a present cell; keeping it", "cell", o.Tile)
				continue
			}
			rec.arts = append(rec.arts, Artifact{Kind: KindBRouterSegment, Cell: o.Tile, State: ArtifactEmpty, Origin: &origin, BuiltAt: &now})
		default:
			if ctx.Err() != nil {
				continue // not tried to the end
			}
			rec.fail(o.Tile, o.Err)
			if wasPresent && !o.ExistingInvalid && !o.KnownMissing {
				// The present file stays; a refused or failed download
				// does not remove it (one the router cannot read is named
				// by the step error and the BRouter status).
				continue
			}
			code, params := CodeCellsFailed, map[string]any(nil)
			if verr, ok := errors.AsType[*osm.SegmentVersionError](o.Err); ok {
				code, params = CodeSegmentFormatMismatch, map[string]any{"got": verr.Got, "want": verr.Want}
			}
			failed := failedSegment(o.Tile, origin, code, params, o.Err, now)
			if o.ExistingInvalid {
				size := o.Bytes
				failed.SizeBytes = &size
			}
			rec.arts = append(rec.arts, failed)
		}
	}
	return s.recordSegments(ctx, rec, runErr)
}

// changedSegmentRow is the row of a cell whose segment another writer
// changed while a step downloaded or built it, leaving one the router can
// read (osm.SegmentOutcome.Changed, osm.SegmentCellResult.Changed): present
// with the size found and without an input version, so that the next build
// or upstream check does not take it for its own result. A download keeps
// the origin of the cell's row (the step's for a new row), a build records
// build.
func changedSegmentRow(cell, origin string, size int64, at time.Time) Artifact {
	return Artifact{Kind: KindBRouterSegment, Cell: cell, State: ArtifactPresent, Origin: &origin, BuiltAt: &at, SizeBytes: &size}
}

func prevSize(prev Artifact, present bool) int64 {
	if present && prev.SizeBytes != nil {
		return *prev.SizeBytes
	}
	return 0
}

func failedSegment(cell, origin, code string, params map[string]any, err error, at time.Time) Artifact {
	msg := "failed"
	if err != nil {
		msg = err.Error()
	}
	return Artifact{Kind: KindBRouterSegment, Cell: cell, State: ArtifactFailed, Origin: &origin,
		Error: &ErrorInfo{Code: code, Params: params, Message: msg, At: &at}}
}

// segmentRecord collects the rows and versions a segment pass writes.
type segmentRecord struct {
	requested int
	arts      []Artifact
	versions  map[string]string
	wrote     bool
	bytes     int64 // change of the volume
	unchanged int   // present cells confirmed current
	failed    []string
	firstErr  error
	// mismatched counts the failed cells whose segment has another format
	// version than lookups.dat; versionErr is the first of them.
	mismatched    int
	versionErr    *osm.SegmentVersionError
	mixedVersions bool
}

func (r *segmentRecord) fail(cell string, err error) {
	r.failed = append(r.failed, cell)
	if r.firstErr == nil {
		r.firstErr = err
	}
	if verr, ok := errors.AsType[*osm.SegmentVersionError](err); ok {
		r.mismatched++
		if r.versionErr == nil {
			r.versionErr = verr
		} else if verr.Got != r.versionErr.Got || verr.Want != r.versionErr.Want {
			r.mixedVersions = true
		}
	}
}

// recordSegments writes the rows of a segment pass, then the input versions
// of the cells it made or confirmed, and returns the step's result and
// error. After a stop the cells not finished are not written.
func (s *steps) recordSegments(ctx context.Context, rec segmentRecord, runErr error) (StepResult, error) {
	rctx, cancel := recordContext(ctx)
	defer cancel()
	res := StepResult{Wrote: rec.wrote, Stats: StepStats{Cells: rec.requested}}
	if rec.bytes > 0 {
		res.Stats.VolumeBytes = map[string]int64{tasks.VolumeBRouter: rec.bytes}
	}
	if err := UpsertArtifacts(rctx, s.cfg.DB, rec.arts); err != nil {
		return res, fmt.Errorf("record %s cells: %w", KindBRouterSegment, err)
	}
	if err := SetInputVersions(rctx, s.cfg.DB, KindBRouterSegment, rec.versions); err != nil {
		return res, err
	}
	slog.Info("geodata: segments done", "requested", rec.requested, "written", len(rec.arts)-len(rec.failed),
		"unchanged", rec.unchanged, "failed", len(rec.failed))
	switch {
	case ctx.Err() != nil:
		return res, stopped(ctx)
	case runErr != nil:
		return res, &StepError{Code: CodeStepFailed, Params: map[string]any{"step": string(StepBRouterSegments)}, Message: runErr.Error(), Err: runErr}
	case len(rec.failed) > 0 && rec.mismatched == len(rec.failed):
		// Every failure is a segment the router could not read: name the
		// cause, retrying does not help.
		params := map[string]any{"kind": string(KindBRouterSegment), "failed": len(rec.failed),
			"cells": rec.failed[:min(len(rec.failed), maxFailedCellsListed)]}
		if !rec.mixedVersions {
			params["got"], params["want"] = rec.versionErr.Got, rec.versionErr.Want
		}
		params["mixed_versions"] = rec.mixedVersions
		msg := fmt.Sprintf("%d of %d cells refused: %v", len(rec.failed), rec.requested, rec.versionErr)
		if rec.mixedVersions {
			msg = fmt.Sprintf("%d of %d cells refused: incompatible segment format versions", len(rec.failed), rec.requested)
		}
		return res, &StepError{Code: CodeSegmentFormatMismatch, Params: params, Message: msg, Err: rec.versionErr}
	case len(rec.failed) > 0:
		params := map[string]any{"kind": string(KindBRouterSegment), "failed": len(rec.failed),
			"cells": rec.failed[:min(len(rec.failed), maxFailedCellsListed)]}
		msg := fmt.Sprintf("%d of %d cells failed", len(rec.failed), rec.requested)
		if rec.firstErr != nil {
			params["error"] = rec.firstErr.Error()
			msg += ": " + rec.firstErr.Error()
		}
		return res, &StepError{Code: CodeCellsFailed, Params: params, Message: msg, Err: rec.firstErr}
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// Build mode
// ---------------------------------------------------------------------------

// errSourceMissing is the error of a cell whose input area has no file.
var errSourceMissing = errors.New("map data file missing")

// CodeBuildUnavailable is the error of the segment step, and of the cells it
// would build, when the stored policy builds segments but the process
// running the step lacks the segment build capability
// (Policy.SegmentBuildUnavailable). The step does not fall back to
// downloads: that would replace the segments behind the admin's back.
const CodeBuildUnavailable = "build_unavailable"

// CodeSegmentFormatMismatch is the error of a downloaded segment cell, and
// of the step when every failed cell is one, whose file has another format
// version than the router's lookups.dat (params got, want): the router
// cannot read it, so it is refused and a present file stays.
const CodeSegmentFormatMismatch = "segment_format_mismatch"

// errBuildUnavailable is the error of a cell the step would build without
// the capability.
var errBuildUnavailable = errors.New("segments are built here, but this process cannot build them")

// segmentSources returns the files a cell of the 5° grid is built from: the
// source file of each catalogue area and the kept extract of each rectangle
// among InputAreas, without repeats. missing names the first input area
// whose file is not on disk (empty when all are there).
func (s *steps) segmentSources(c Cell, areas []Area) (files []string, missing *Area, err error) {
	for _, a := range InputAreas(c, areas) {
		p, err := s.cfg.Dirs.SourcePath(importFileID(a))
		if err != nil {
			return nil, nil, err
		}
		size, ok, err := fileExists(p)
		if err != nil {
			return nil, nil, err
		}
		if !ok || size == 0 {
			return nil, &a, nil
		}
		if !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	return files, nil, nil
}

// buildSegments builds the segments of the bbox that are missing, failed or
// outdated (every one for the admin's rebuild) from the map data of the
// areas whose bbox reaches the cell plus SegmentSourceBuffer, one cell at a
// time. Each built cell stores the input version it was built from. A cell
// one of whose input areas has no file on disk fails with source_missing.
// The area itself must have imported map data.
func (s *steps) buildSegments(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if !a.HasFeature(FeatureOSMData) || a.OSMGeneration == 0 {
		reason := "no_osm_data"
		if a.HasFeature(FeatureOSMData) {
			reason = "not_imported"
		}
		return StepResult{}, &StepError{Code: CodeSourceMissing, Params: map[string]any{"area": a.ID, "reason": reason},
			Message: "segments are built from the area's map data, which it has not imported"}
	}
	if s.cfg.Dirs.OSM == "" {
		return StepResult{}, volumeMissing(tasks.VolumeOSM)
	}
	areas, err := ListAreas(ctx, s.cfg.DB)
	if err != nil {
		return StepResult{}, err
	}
	// The reconciler's copy carries the generations of earlier steps.
	if i := slices.IndexFunc(areas, func(x Area) bool { return x.ID == a.ID }); i >= 0 {
		areas[i] = a
	} else {
		areas = append(areas, a)
	}
	env := s.cfg.Segments.SegmentVersionEnv(s.cfg.Dirs, BRouterModeBuild)
	ids := CellIDsFor(KindBRouterSegment, a.BBox)
	todo := ids
	if in.Cells != nil {
		todo = in.Cells
	} else if !StepCellScope(StepBRouterSegments, in.Work, a, in.Policy).All {
		st, err := CellsToBuild(ctx, s.cfg.DB, env, KindBRouterSegment, ids, areas)
		if err != nil {
			return StepResult{}, err
		}
		todo = st.All()
	}
	if len(todo) == 0 {
		return StepResult{NoWork: true}, nil
	}
	if in.Policy.SegmentBuildUnavailable {
		return s.buildUnavailable(ctx, todo)
	}
	versions, err := InputVersions(ctx, s.cfg.DB, env, KindBRouterSegment, todo, areas)
	if err != nil {
		return StepResult{}, err
	}
	build := s.cfg.Segments.Build
	if build == nil {
		build = osm.BuildSegmentCell
	}
	prog := newStepProgress(in.Reporter)
	now := time.Now().UTC()
	origin := OriginBuild
	rec := segmentRecord{requested: len(todo), versions: map[string]string{}}
	for i, id := range todo {
		if ctx.Err() != nil {
			break
		}
		prog.report(int64(i), int64(len(todo)))
		c, err := ParseCell(KindBRouterSegment, id)
		if err != nil {
			return StepResult{}, err
		}
		files, missing, err := s.segmentSources(c, areas)
		if err != nil {
			return StepResult{}, err
		}
		if missing != nil {
			err := fmt.Errorf("%w: area %s", errSourceMissing, missing.ID)
			rec.fail(id, err)
			rec.arts = append(rec.arts, failedSegment(id, origin, CodeSourceMissing,
				map[string]any{"area": missing.ID, "source": importFileID(*missing)}, err, now))
			continue
		}
		// The volume changes by the size of the file on disk, whatever its
		// row says (a failed build leaves the file of the cell in place).
		before, err := segmentFileSize(s.cfg.Dirs.BRouter, c)
		if err == nil {
			// A file that cannot be read at the moment is not replaced: do
			// not build for hours first.
			_, _, err = osm.OtherSegmentVersion(filepath.Join(s.cfg.Dirs.BRouter, id+".rd5"), 0)
		}
		if err != nil {
			rec.fail(id, err)
			rec.arts = append(rec.arts, failedSegment(id, origin, CodeCellsFailed, nil, err, now))
			continue
		}
		cb := c.BBox()
		m := SegmentSourceBuffer
		r, err := build(ctx, osm.SegmentCellBuild{
			Cell:        id,
			Bounds:      osm.ExtractBBox{MinLon: cb.MinLon, MinLat: cb.MinLat, MaxLon: cb.MaxLon, MaxLat: cb.MaxLat},
			Clip:        osm.ExtractBBox{MinLon: cb.MinLon - m, MinLat: cb.MinLat - m, MaxLon: cb.MaxLon + m, MaxLat: cb.MaxLat + m},
			Sources:     files,
			SegmentsDir: s.cfg.Dirs.BRouter,
			Paths:       osm.BRouterPaths{ProfilesDir: env.ProfilesDir, DEMDir: s.cfg.Dirs.DEM, Jar: env.BRouterJar},
		})
		switch {
		case err != nil && ctx.Err() != nil:
			// Stopped: the cell was not built to the end.
		case err != nil:
			// The builder replaces the file only on success: a file of the
			// cell stays as it was.
			slog.Warn("geodata: segment build failed", "cell", id, "error", err)
			rec.fail(id, err)
			rec.arts = append(rec.arts, failedSegment(id, origin, CodeCellsFailed, nil, err, now))
		case r.NoData:
			// The builder proved that the areas have nothing routable inside
			// the cell (osm.SegmentCellResult.NoData): a file there (an
			// earlier download) would not match the empty row.
			freed, removed, rmErr := s.removeEmptySegment(ctx, c)
			if rmErr != nil {
				rec.fail(id, rmErr)
				rec.arts = append(rec.arts, failedSegment(id, origin, CodeCellsFailed, nil, rmErr, now))
				continue
			}
			rec.bytes -= freed
			rec.arts = append(rec.arts, Artifact{Kind: KindBRouterSegment, Cell: id, State: ArtifactEmpty, Origin: &origin, BuiltAt: &now})
			rec.versions[id] = versions[id]
			rec.wrote = rec.wrote || removed
		case r.Changed:
			rec.arts = append(rec.arts, changedSegmentRow(id, origin, r.Bytes, now))
			rec.wrote = true
			rec.bytes += r.Bytes - before
		default:
			size := r.Bytes
			rec.arts = append(rec.arts, Artifact{Kind: KindBRouterSegment, Cell: id, State: ArtifactPresent, Origin: &origin, BuiltAt: &now, SizeBytes: &size})
			rec.versions[id] = versions[id]
			rec.wrote = true
			rec.bytes += r.Bytes - before
		}
	}
	if ctx.Err() == nil {
		prog.report(int64(len(todo)), int64(len(todo)))
	}
	return s.recordSegments(ctx, rec, nil)
}

// buildUnavailable marks the cells the build would make failed with
// CodeBuildUnavailable and returns the step's error. Their files stay: a
// present cell keeps serving its file until a process that can build
// replaces it.
func (s *steps) buildUnavailable(ctx context.Context, todo []string) (StepResult, error) {
	now := time.Now().UTC()
	origin := OriginBuild
	arts := make([]Artifact, 0, len(todo))
	for _, id := range todo {
		arts = append(arts, failedSegment(id, origin, CodeBuildUnavailable, nil, errBuildUnavailable, now))
	}
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if err := UpsertArtifacts(rctx, s.cfg.DB, arts); err != nil {
		return StepResult{}, fmt.Errorf("record %s cells: %w", KindBRouterSegment, err)
	}
	slog.Warn("geodata: segments are built here, but this process lacks the segment build capability",
		"cells", len(todo))
	return StepResult{Stats: StepStats{Cells: len(todo)}}, &StepError{Code: CodeBuildUnavailable,
		Params:  map[string]any{"step": string(StepBRouterSegments), "cells": len(todo)},
		Message: fmt.Sprintf("%s for %d cells", errBuildUnavailable, len(todo))}
}

// segmentFileSize returns the size of the segment file of c (0 when there
// is none).
func segmentFileSize(dir string, c Cell) (int64, error) {
	name, _ := c.FileName()
	fi, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("segment %s is not a regular file", name)
	}
	return fi.Size(), nil
}

// removeEmptySegment removes the segment file of a cell without data. It
// returns the bytes freed and whether there was a file. One of another format
// version is kept for a rollback and frees nothing; one that cannot be read
// at the moment stays with an error.
func (s *steps) removeEmptySegment(ctx context.Context, c Cell) (freed int64, removed bool, err error) {
	want, err := osm.ReadLookupVersion(s.cfg.Segments.ProfilesDir)
	if err != nil {
		want = 0 // the version is unknown: nothing to keep
	}
	return osm.RemoveSegment(ctx, s.cfg.Dirs.BRouter, c.ID(), want)
}
