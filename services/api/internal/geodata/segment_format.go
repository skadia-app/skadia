package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// SegmentFormatKey is the task key and built-in schedule key of
// geodata.segment_format.
const SegmentFormatKey = "geodata.segment_format"

const (
	// segmentRollbackAge is how long replaced segments and the replaced
	// lookup table are kept.
	segmentRollbackAge = 30 * 24 * time.Hour
	// segmentFormatInterval is the rhythm of the built-in schedule: it
	// repeats what failed and removes the files kept for a rollback.
	segmentFormatInterval = 24 * time.Hour
	// segmentArrivalTime is how long after its last change a damaged segment
	// outside every area may still be a file being copied there.
	segmentArrivalTime = time.Hour
)

// MessageSegmentsNotReplaced is the message code of a failed run. Params:
// failed (the segments of areas the router still cannot read).
const MessageSegmentsNotReplaced = "geodata.errors.segments_not_replaced"

// SegmentFormatConfig wires a SegmentFormatter. DB and Steps are required.
type SegmentFormatConfig struct {
	DB DB
	// Steps are the steps of applying areas: the run uses the segment step
	// with its directories and profiles.
	Steps *Steps
	// Policy returns the derived data policy; nil: manual, download.
	Policy func() Policy
	// CheckDisk defaults to tasks.CheckDisk.
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// VersionChanged is called after the run bumped geodata.version;
	// defaults to capabilities.InvalidateCache.
	VersionChanged func(ctx context.Context, version int64)
	// Now is the clock; nil: time.Now.
	Now func() time.Time
}

// SegmentFormatter is the run of geodata.segment_format: it replaces the
// installed BRouter segments the router cannot read, which is every segment
// after an update that changes the lookup version. It works on these cells
// only. Other outdated data of the areas keeps waiting for the policy.
type SegmentFormatter struct {
	cfg SegmentFormatConfig
}

// NewSegmentFormatter returns a formatter; missing hooks get their defaults.
func NewSegmentFormatter(cfg SegmentFormatConfig) *SegmentFormatter {
	if cfg.Policy == nil {
		cfg.Policy = func() Policy { return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload} }
	}
	if cfg.CheckDisk == nil {
		cfg.CheckDisk = tasks.CheckDisk
	}
	if cfg.VersionChanged == nil {
		cfg.VersionChanged = func(context.Context, int64) { capabilities.InvalidateCache() }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &SegmentFormatter{cfg: cfg}
}

// SegmentFormatDefinition returns the catalogue entry of
// geodata.segment_format (resource geodata, so it never works next to a run
// that applies areas). Its daily schedule is required. After a start with
// unreadable segments the server requests a run at once, also outside the
// maintenance window, because every BRouter route through them fails.
func SegmentFormatDefinition(f *SegmentFormatter, gate *AdoptionGate) tasks.Definition {
	return tasks.Definition{
		Key:      SegmentFormatKey,
		Scope:    tasks.ScopeSystem,
		Locality: tasks.Cluster,
		Resource: tasks.ResourceGeodata,
		VolumesFn: func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			vs, err := areaVolumeLookup(ctx, tx, f.cfg.DB)
			if err != nil || slices.Contains(vs, tasks.VolumeBRouter) {
				return vs, err
			}
			return append(vs, tasks.VolumeBRouter), nil
		},
		MaxRuntime:   reconcileMaxRuntime,
		DiskGuard:    true,
		Enabled:      gate.Enabled,
		DisabledCode: DisabledNotAdopted,
		Run:          f.Run,
		Builtin: &tasks.BuiltinSchedule{
			Key:      SegmentFormatKey,
			Timing:   tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: int(segmentFormatInterval / time.Second)},
			Required: true,
		},
	}
}

// segmentFormatWork is what the installed segments need.
type segmentFormatWork struct {
	lookupVersion int
	// areas are the areas with unreadable cells; every cell belongs to one
	// of them only, although several areas may share it.
	areas []segmentFormatArea
	// unassigned are the unreadable cells no area with BRouter routing has.
	unassigned []string
}

type segmentFormatArea struct {
	area  Area
	cells []string
}

// areaCells returns the unreadable cells of the areas.
func (w segmentFormatWork) areaCells() []string {
	var ids []string
	for _, a := range w.areas {
		ids = append(ids, a.cells...)
	}
	return ids
}

// without returns w without the cells in tried.
func (w segmentFormatWork) without(tried map[string]bool) segmentFormatWork {
	left := func(ids []string) []string {
		return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return tried[id] })
	}
	out := segmentFormatWork{lookupVersion: w.lookupVersion, unassigned: left(w.unassigned)}
	for _, a := range w.areas {
		if cells := left(a.cells); len(cells) > 0 {
			out.areas = append(out.areas, segmentFormatArea{area: a.area, cells: cells})
		}
	}
	return out
}

func (w segmentFormatWork) empty() bool { return len(w.areas)+len(w.unassigned) == 0 }

func (f *SegmentFormatter) dirs() (segments, profiles string) {
	return f.cfg.Steps.s.cfg.Dirs.BRouter, f.cfg.Steps.s.cfg.Segments.ProfilesDir
}

// work compares the installed segments with lookups.dat and assigns the
// unreadable ones to the areas.
func (f *SegmentFormatter) work(ctx context.Context, p Policy) (segmentFormatWork, error) {
	segments, profiles := f.dirs()
	// Without segments there may be no lookups.dat either (no BRouter here).
	if files, _ := filepath.Glob(filepath.Join(segments, "*.rd5")); segments == "" || len(files) == 0 {
		return segmentFormatWork{}, nil
	}
	rep, err := osm.CheckSegmentVersions(segments, profiles)
	if err != nil {
		return segmentFormatWork{}, fmt.Errorf("check segment versions: %w", err)
	}
	if len(rep.Incompatible) == 0 {
		return segmentFormatWork{}, nil
	}
	areas, err := ListAreas(ctx, f.cfg.DB)
	if err != nil {
		return segmentFormatWork{}, err
	}
	w := assignSegments(rep.Incompatible, segmentFormatAreas(areas, p))
	w.lookupVersion = rep.LookupVersion
	return w, nil
}

// segmentFormatAreas returns the areas with BRouter routing. When segments
// are built here, those with imported map data come first: only such an area
// can build.
func segmentFormatAreas(areas []Area, p Policy) []Area {
	var first, rest []Area
	for _, a := range areas {
		switch {
		case !a.HasFeature(FeatureRoutingBRouter) || a.HasOp(OpDelete):
		case p.BuildsSegments() && !segmentSourceArea(a):
			rest = append(rest, a)
		default:
			first = append(first, a)
		}
	}
	return append(first, rest...)
}

// assignSegments gives every cell of ids to the first area that has it.
func assignSegments(ids []string, areas []Area) segmentFormatWork {
	left := map[string]bool{}
	for _, id := range ids {
		left[id] = true
	}
	var w segmentFormatWork
	for _, a := range areas {
		var cells []string
		for _, id := range CellIDsFor(KindBRouterSegment, a.BBox) {
			if left[id] {
				cells = append(cells, id)
				delete(left, id)
			}
		}
		if len(cells) > 0 {
			w.areas = append(w.areas, segmentFormatArea{area: a, cells: cells})
		}
	}
	w.unassigned = slices.Sorted(maps.Keys(left))
	return w
}

// Due reports whether installed segments cannot be read by the router.
func (f *SegmentFormatter) Due(ctx context.Context) (bool, error) {
	w, err := f.work(ctx, f.cfg.Policy())
	return !w.empty(), err
}

// RunState reports whether a run is active and whether an admin cancelled
// one since then.
func (f *SegmentFormatter) RunState(ctx context.Context, since time.Time) (running, cancelled bool, err error) {
	err = f.cfg.DB.QueryRow(ctx, `
		SELECT COALESCE(bool_or(j.status = 'running'), false),
		       COALESCE(bool_or(j.status = 'failed' AND j.error = $2 AND j.finished_at >= $3), false)
		  FROM background_jobs j JOIN task_schedules s ON s.id = j.schedule_id
		 WHERE s.builtin_key = $1`, SegmentFormatKey, tasks.CodeCancelled, since).Scan(&running, &cancelled)
	if err != nil {
		return false, false, fmt.Errorf("state of %s: %w", SegmentFormatKey, err)
	}
	return running, cancelled, nil
}

// failedBefore reports whether the run before this one failed.
func (f *SegmentFormatter) failedBefore(ctx context.Context) bool {
	var failed bool
	err := f.cfg.DB.QueryRow(ctx, `SELECT consecutive_failures > 0 FROM task_schedules WHERE builtin_key = $1`,
		SegmentFormatKey).Scan(&failed)
	return err == nil && failed
}

// Run replaces the unreadable segments of the areas with the segment step in
// the stored mode (download or build) and sets those of no area aside. A
// replaced segment is kept for a rollback; one that cannot be replaced stays
// in place and fails the run. Kept files are deleted after
// segmentRollbackAge, except those of the cells of areas that are still
// unreadable and, as long as there are any, the lookup tables. The admins are
// not told again when a daily run fails like the run before it.
func (f *SegmentFormatter) Run(ctx context.Context, rc tasks.RunContext) error {
	err := f.run(ctx, rc)
	if err != nil && rc.TriggeredBy == tasks.TriggerSchedule && f.failedBefore(ctx) {
		return tasks.NotifiedError(err)
	}
	return err
}

// segmentFormatPasses bounds the passes of a run. A further one is needed
// only when an area changed during the run and its cells moved to another.
const segmentFormatPasses = 3

func (f *SegmentFormatter) run(ctx context.Context, rc tasks.RunContext) error {
	p := f.cfg.Policy()
	rep := rc.Reporter
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	// Old files go first: the new segments may need their space. This only
	// removes data, so the disk guard pauses.
	rep.PauseDiskGuard(true)
	segments, _ := f.dirs()
	// Left by killed downloads; one that still works was written to lately.
	removeStaleTemps(segments, segmentDownloadTempPatterns, f.cfg.Now().Add(-time.Hour))
	w, err := f.work(ctx, p)
	if err == nil {
		f.removeRollback(w.areaCells())
	}
	rep.PauseDiskGuard(false)
	if err != nil {
		return err
	}
	var errs []error
	tried := map[string]bool{}
	for range segmentFormatPasses {
		todo := w.without(tried)
		if todo.empty() {
			break
		}
		wrote, err := f.replace(ctx, rc.JobID, rep, p, todo, tried)
		if wrote {
			f.bumpVersion(ctx)
		}
		if ctx.Err() != nil {
			return stopped(ctx)
		}
		errs = append(errs, err)
		if w, err = f.work(ctx, p); err != nil {
			return errors.Join(append(errs, err)...)
		}
	}
	left := w.areaCells()
	f.removeRollback(left)
	if len(left) > 0 {
		rep.SetMessage(MessageSegmentsNotReplaced, map[string]any{"failed": len(left)})
		errs = append(errs, fmt.Errorf("%d unreadable segments not replaced", len(left)))
	}
	return errors.Join(errs...)
}

// removeRollback deletes what was kept for a rollback long enough. left are
// the cells of areas the router still cannot read.
func (f *SegmentFormatter) removeRollback(left []string) {
	segments, profiles := f.dirs()
	removed, err := osm.RemoveRollback(segments, profiles, f.cfg.Now().Add(-segmentRollbackAge), left)
	if len(removed) > 0 {
		slog.Info("geodata: files kept for a BRouter rollback deleted", "lookup_versions", removed)
	}
	if err != nil {
		// Routing is fine; the next run tries again.
		slog.Warn("geodata: deleting the files kept for a BRouter rollback failed", "error", err)
	}
}

// replace does the work w and adds the cells it worked on to tried. It
// reports whether files changed.
func (f *SegmentFormatter) replace(ctx context.Context, jobID string, rep tasks.Reporter, p Policy, w segmentFormatWork,
	tried map[string]bool) (bool, error) {
	segments, _ := f.dirs()
	var (
		wrote bool
		errs  []error
	)
	// The router reads none of these, and no run would ever replace them.
	for _, id := range w.unassigned {
		tried[id] = true
		moved, err := f.setAside(ctx, id, w.lookupVersion)
		if err != nil {
			errs = append(errs, err)
		}
		if !moved {
			continue
		}
		wrote = true
		slog.Info("geodata: unreadable segment outside every area set aside", "cell", id)
	}
	for _, a := range w.areas {
		if ctx.Err() != nil {
			break
		}
		a, err := f.current(ctx, a)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(a.cells) == 0 {
			continue
		}
		for _, id := range a.cells {
			tried[id] = true
		}
		rep.BeginUnit(a.area.Label, 0)
		rep.SetPhase(string(StepBRouterSegments))
		// Without space for all cells: one by one, as many as fit.
		blocks := [][]string{a.cells}
		if len(a.cells) > 1 && !f.checkDisk(ctx, a.cells).OK {
			blocks = slices.Collect(slices.Chunk(a.cells, 1))
		}
		var noSpace []string
		for _, cells := range blocks {
			if ctx.Err() != nil {
				break
			}
			if check := f.checkDisk(ctx, cells); !check.OK {
				noSpace = append(noSpace, cells...)
				slog.Warn("geodata: not enough disk space to replace segments", "area", a.area.ID, "cells", cells,
					"missing", check.Missing, "errors", check.Errors)
				continue
			}
			res, err := f.cfg.Steps.RunStep(ctx, StepBRouterSegments, StepInput{
				JobID: jobID, Area: a.area, Reporter: rep, Policy: p, Cells: cells,
			})
			wrote = wrote || res.Wrote
			if err != nil {
				errs = append(errs, fmt.Errorf("area %s: %w", a.area.ID, err))
				continue
			}
			slog.Info("geodata: segments of another format replaced", "area", a.area.ID, "cells", cells)
		}
		if len(noSpace) > 0 {
			errs = append(errs, fmt.Errorf("area %s: not enough disk space to replace %d segments (%d bytes needed)",
				a.area.ID, len(noSpace), segmentBytes(segments, noSpace)))
		}
	}
	return wrote, errors.Join(errs...)
}

// checkDisk checks the space for replacing cells. The replaced files are
// kept, so the new ones need space of their own.
func (f *SegmentFormatter) checkDisk(ctx context.Context, cells []string) tasks.DiskCheck {
	segments, _ := f.dirs()
	return f.cfg.CheckDisk(ctx, tasks.DiskNeed{Volumes: []tasks.VolumeNeed{{Volume: tasks.VolumeBRouter,
		Persistent: segmentBytes(segments, cells), Measured: true}}})
}

// setAside sets the segment of a cell no area has aside. Its row goes first:
// a row without a file would keep a new area from downloading the cell. A
// segment the router can read by now stays, and so does a damaged one that
// changed lately: somebody may be copying it there.
func (f *SegmentFormatter) setAside(ctx context.Context, id string, want int) (bool, error) {
	segments, _ := f.dirs()
	path := filepath.Join(segments, id+".rd5")
	err := osm.CheckSegmentFile(path, want)
	if err == nil {
		return false, nil
	}
	if osm.IsDamagedSegment(err) {
		if fi, err := os.Stat(path); err == nil && f.cfg.Now().Sub(fi.ModTime()).Abs() < segmentArrivalTime {
			slog.Info("geodata: damaged segment outside every area changed lately; a later run sets it aside", "cell", id)
			return false, nil
		}
	}
	if _, _, err := osm.OtherSegmentVersion(path, want); err != nil {
		return false, err // the file stays, and so does its row
	}
	if _, err := DeleteArtifactRow(ctx, f.cfg.DB, KindBRouterSegment, id); err != nil {
		return false, err
	}
	return osm.SetAsideSegment(ctx, segments, id, want)
}

// current returns a with the area as it is now and the cells it still has:
// a planned change may apply while the run works. No cells are left for an
// area that is gone.
func (f *SegmentFormatter) current(ctx context.Context, a segmentFormatArea) (segmentFormatArea, error) {
	area, err := GetArea(ctx, f.cfg.DB, a.area.ID)
	if errors.Is(err, ErrNotFound) {
		return segmentFormatArea{}, nil
	}
	if err != nil {
		return segmentFormatArea{}, fmt.Errorf("area %s: %w", a.area.ID, err)
	}
	w := assignSegments(a.cells, segmentFormatAreas([]Area{area}, Policy{}))
	if len(w.areas) == 0 {
		return segmentFormatArea{}, nil
	}
	return w.areas[0], nil
}

// segmentBytes returns the size of the segment files of cells.
func segmentBytes(dir string, cells []string) int64 {
	var n int64
	for _, id := range cells {
		if c, err := ParseCell(KindBRouterSegment, id); err == nil {
			size, _ := segmentFileSize(dir, c) // an unreadable file fails in the step
			n += size
		}
	}
	return n
}

// bumpVersion tells every process that files changed, also after a stop.
func (f *SegmentFormatter) bumpVersion(ctx context.Context) {
	ctx, cancel := recordContext(ctx)
	defer cancel()
	v, err := BumpVersion(ctx, f.cfg.DB)
	if err != nil {
		slog.Warn("geodata: bumping the geodata version failed", "error", err)
		return
	}
	f.cfg.VersionChanged(ctx, v)
}
