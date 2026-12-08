package geodata

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// StepID names one step of applying an area (attempt.done, working_step,
// last_run_stats keys).
type StepID string

// The steps of applying an area, in the order they run.
const (
	StepSourceFetch     StepID = "source_fetch"
	StepOSMImport       StepID = "osm_import"
	StepOSMEnrich       StepID = "osm_enrich"
	StepDEMDownload     StepID = "dem_download"
	StepBRouterSegments StepID = "brouter_segments"
	StepCoverageBuild   StepID = "coverage_build"
	StepRoutingTiles    StepID = "routing_tiles"
	StepFinalize        StepID = "finalize"
)

// The removal steps (delete and remove_osm ops). They run before the steps
// above, without a disk check and with the disk guard paused.
const (
	StepOSMRemove    StepID = "osm_remove"
	StepSourceRemove StepID = "source_remove"
)

// ApplySteps lists the work steps of an area in execution order (finalize is
// done by the reconciler itself).
var ApplySteps = []StepID{
	StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich, StepDEMDownload,
	StepBRouterSegments, StepCoverageBuild, StepRoutingTiles,
}

// RemovalSteps lists the removal steps in execution order.
var RemovalSteps = []StepID{StepOSMRemove, StepSourceRemove}

// stepPrerequisites lists, per step, the earlier steps whose failure skips
// it: a failing step skips the steps that depend on it, the others of the
// area still run.
var stepPrerequisites = map[StepID][]StepID{
	StepOSMExtract:    {StepSourceFetch},
	StepOSMImport:     {StepSourceFetch, StepOSMExtract},
	StepOSMEnrich:     {StepSourceFetch, StepOSMExtract, StepOSMImport},
	StepCoverageBuild: {StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich},
	StepRoutingTiles:  {StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich, StepDEMDownload, StepCoverageBuild},
	StepSourceRemove:  {StepOSMRemove},
}

// Prerequisites returns the steps whose failure skips step.
func (s StepID) Prerequisites() []StepID { return slices.Clone(stepPrerequisites[s]) }

// CellKinds returns the grid kinds a step writes (the kinds the finalize
// inventory scan covers after it executed).
func (s StepID) CellKinds() []CellKind {
	switch s {
	case StepDEMDownload:
		return []CellKind{KindDEMCell}
	case StepBRouterSegments:
		return []CellKind{KindBRouterSegment}
	case StepCoverageBuild:
		return []CellKind{KindCoverageTile}
	case StepRoutingTiles:
		// The landmark data the tile build prepares is not recorded as an
		// artifact yet (no step writes its row, the scan skips the kind), so
		// the step does not claim the kind.
		return []CellKind{KindRoutingTile}
	}
	return nil
}

// isRemoval reports whether s is a removal step.
func (s StepID) isRemoval() bool { return s == StepOSMRemove || s == StepSourceRemove }

// Work names the work one attempt on an area carries out: the values
// captured when the area started (§ resuming). An attempt is continued only
// while all three are unchanged.
type Work struct {
	Rev       int64      // desired_rev
	RefreshAt *time.Time // refresh_requested_at
	Ops       []Op       // requested_ops
}

// HasOp reports whether op was captured.
func (w Work) HasOp(op Op) bool { return slices.Contains(w.Ops, op) }

// RefreshOnly reports whether the work is a refresh without a pending
// revision: such a pass runs the OSM steps only.
func (w Work) RefreshOnly(appliedRev int64) bool { return w.Rev <= appliedRev }

// StepInput is what a step function receives.
type StepInput struct {
	JobID    string
	Area     Area // the area as the reconciler sees it (generations updated by earlier steps)
	Work     Work
	Attempt  Attempt // StepStarted[step] is when the step first began in this attempt
	Reporter tasks.Reporter
	// IgnoreDisk is set when an admin confirmed the plan with the override:
	// a step skips its own disk checks.
	IgnoreDisk bool
}

// StepResult is the outcome of a step that returned.
type StepResult struct {
	// NoWork reports that the step found nothing to do after all: it is not
	// recorded in attempt.done.
	NoWork bool
	// Wrote reports that the step changed OSM tables or geodata files; the
	// area's finalize then bumps geodata.version.
	Wrote bool
	// NoData (osm_import) reports an import that produced no rows.
	NoData bool
	// CellsAdded (dem_download) is the number of elevation cells added; any
	// makes routing_tiles rebuild in this attempt.
	CellsAdded int
	// Stats are the step's figures; Seconds is filled in by the reconciler
	// when zero.
	Stats StepStats
}

// StepError is a step failure with a structured code (the pipeline's code or
// the step's own, e.g. source_too_old, source_missing).
type StepError struct {
	Code    string
	Params  map[string]any
	Message string
	Err     error
}

func (e *StepError) Error() string {
	switch {
	case e.Message != "":
		return e.Code + ": " + e.Message
	case e.Err != nil:
		return e.Code + ": " + e.Err.Error()
	}
	return e.Code
}

func (e *StepError) Unwrap() error { return e.Err }

// CodeStepFailed is the code of a step failure that carries no code of its
// own.
const CodeStepFailed = "step_failed"

// StepRunner executes the steps of an area. A step may return a result
// together with an error (cells it completed before it failed).
type StepRunner interface {
	RunStep(ctx context.Context, step StepID, in StepInput) (StepResult, error)
}

// RunPreparer is implemented by a StepRunner that clears up after runs that
// were killed. The reconciler calls PrepareRun once at the start of every
// run, after the areas of ended runs were released. The run holds the
// geodata resource, so no step of another run (and no other geodata job) is
// active: whatever temporary state a step leaves while it works is stale.
// started is the start of the run; only what is older is removed.
type RunPreparer interface {
	PrepareRun(ctx context.Context, started time.Time)
}

// StepFunc is one step function.
type StepFunc func(ctx context.Context, in StepInput) (StepResult, error)

// StepSet is a StepRunner built from step functions. A step without a
// function fails with CodeStepFailed.
type StepSet map[StepID]StepFunc

// ErrStepUnavailable is returned for a step the runner does not provide.
var ErrStepUnavailable = errors.New("geodata: step not available")

// RunStep implements StepRunner.
func (s StepSet) RunStep(ctx context.Context, step StepID, in StepInput) (StepResult, error) {
	fn := s[step]
	if fn == nil {
		return StepResult{}, fmt.Errorf("%w: %s", ErrStepUnavailable, step)
	}
	return fn(ctx, in)
}

// WorkState is what the has-work rules read: the area, the captured work,
// the attempt and the state of its sources, its import record and its
// grids.
type WorkState struct {
	Area    Area
	Work    Work
	Attempt Attempt
	// Sources are the area's geo_sources rows (missing rows are absent).
	Sources []Source
	// ImportedCategories is osm_import_regions.categories of the area; nil
	// when the area has no such row.
	ImportedCategories []string
	// CellsComplete reports, per kind, whether every desired cell of the
	// area's bbox is present or empty.
	CellsComplete map[CellKind]bool
}

// HasWork reports whether step has work for the area (§ step table). A step
// already in attempt.done never has work in the same attempt. In a
// refresh-only pass the grid steps (4–7) have none.
func HasWork(step StepID, s WorkState) bool {
	if s.Attempt.IsDone(string(step)) {
		return false
	}
	a := s.Area
	refreshOnly := s.Work.RefreshOnly(a.AppliedRev)
	switch step {
	case StepOSMRemove, StepSourceRemove:
		return s.Work.HasOp(OpDelete) || s.Work.HasOp(OpRemoveOSM)
	case StepSourceFetch:
		if !a.HasFeature(FeatureOSMData) {
			return false
		}
		if s.Work.RefreshAt != nil || s.Work.HasOp(OpRedownload) {
			return true
		}
		return !sourcesPresent(a.SourceIDs, s.Sources)
	case StepOSMExtract:
		// Only a rectangle has an extract; it is cut again when the import
		// would read changed sources (the import's own rules). A category
		// change needs no new cut (the extract holds every category), except
		// boundaries switched on: the whole country boundaries are cut only
		// with that category (countryBoundariesWanted).
		if a.Kind != AreaKindBBox || !a.HasFeature(FeatureOSMData) {
			return false
		}
		if a.OSMGeneration == 0 || s.Work.HasOp(OpReimport) || sourcesChanged(a, s.Sources) {
			return true
		}
		return s.Work.Rev > a.AppliedRev && s.ImportedCategories != nil &&
			countryBoundariesWanted(a.Categories) && !countryBoundariesWanted(s.ImportedCategories)
	case StepOSMImport:
		if !a.HasFeature(FeatureOSMData) {
			return false
		}
		if a.OSMGeneration == 0 || s.Work.HasOp(OpReimport) || sourcesChanged(a, s.Sources) {
			return true
		}
		return s.Work.Rev > a.AppliedRev && s.ImportedCategories != nil &&
			!SameCategories(a.Categories, s.ImportedCategories)
	case StepOSMEnrich:
		return a.EnrichedGeneration < a.OSMGeneration
	case StepDEMDownload:
		return !refreshOnly && a.HasFeature(FeatureElevation) && !s.CellsComplete[KindDEMCell]
	case StepBRouterSegments:
		return !refreshOnly && a.HasFeature(FeatureRoutingBRouter) && !s.CellsComplete[KindBRouterSegment]
	case StepCoverageBuild:
		return !refreshOnly && a.HasFeature(FeatureCoverage) &&
			(a.DerivedGeneration[FeatureCoverage] < a.OSMGeneration || s.Work.HasOp(OpRebuild))
	case StepRoutingTiles:
		return !refreshOnly && a.HasFeature(FeatureRoutingBadRouter) &&
			(a.DerivedGeneration[FeatureRoutingBadRouter] < a.OSMGeneration || s.Attempt.DEMAdded || s.Work.HasOp(OpRebuild))
	}
	return false
}

// sourcesPresent reports whether every source of the area is on disk.
func sourcesPresent(ids []string, sources []Source) bool {
	for _, id := range ids {
		i := slices.IndexFunc(sources, func(s Source) bool { return s.ID == id })
		if i < 0 || sources[i].State != SourcePresent {
			return false
		}
	}
	return true
}

// sourcesChanged reports whether a source's sequence or data timestamp
// differs from what the area's last import read (a source patched by an
// earlier, failed run or by another area's run). A sequence the source no
// longer has is not a change by itself: RefreshSourceURLs clears it when the
// feed changes and leaves the file as it is, whose timestamp then decides.
func sourcesChanged(a Area, sources []Source) bool {
	for _, id := range a.SourceIDs {
		imp, ok := a.OSMImportedSources[id]
		if !ok {
			return true
		}
		i := slices.IndexFunc(sources, func(s Source) bool { return s.ID == id })
		if i < 0 {
			return true
		}
		src := sources[i]
		seqChanged := src.Sequence != nil && !equalInt64Ptr(src.Sequence, imp.Sequence)
		if seqChanged || !equalTimePtr(src.SourceTimestamp, imp.SourceTimestamp) {
			return true
		}
	}
	return false
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
