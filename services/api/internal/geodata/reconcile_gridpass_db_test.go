package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// addWideArea creates an area with the bbox of newTestArea (four 1° cells:
// 46_10, 46_11, 47_10, 47_11), which overlaps recBBox (cell 46_10), with its
// manual marker an hour back like addArea.
func addWideArea(h *recHarness, id string, fs ...Feature) {
	h.t.Helper()
	if _, err := CreateArea(context.Background(), h.tx, newTestArea(id, fs...), ActionOptions{}); err != nil {
		h.t.Fatalf("create area %s: %v", id, err)
	}
	h.exec(`UPDATE geo_areas SET manual_requested_at = now() - interval '1 hour' WHERE id = $1`, id)
}

// gridCells are the 1° cells of addWideArea; the first is shared with
// recBBox.
func gridCells(kind CellKind) []Cell {
	var out []Cell
	for _, ll := range [][2]int{{46, 10}, {46, 11}, {47, 10}, {47, 11}} {
		out = append(out, Cell{Kind: kind, Lat: ll[0], Lon: ll[1]})
	}
	return out
}

// callOrder returns the calls as "area:step", in order.
func callOrder(calls []recCall) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.Area + ":" + string(c.Step)
	}
	return out
}

// builtPerCell counts how often each tile id was requested over builds.
func builtPerCell(builds [][]uint32) map[uint32]int {
	out := map[uint32]int{}
	for _, b := range builds {
		for _, id := range b {
			out[id]++
		}
	}
	return out
}

// Two new, overlapping areas applied in one run: every area imports first,
// then the grid steps build each cell once from the inputs of both. Built
// one area after the other, the second import would make the shared cells
// the first area had just built outdated and they would be built again.
func TestReconcile_PendingOverlappingImportsBuildSharedCellsOnce(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	fs := []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter}
	h.addArea("st-f1-a", fs...)
	addWideArea(h, "st-f1-b", fs...)
	e.covCells = gridCells(KindCoverageTile)
	e.tiles.cells = gridCells(KindRoutingTile)
	e.useRealSteps(StepCoverageBuild, StepRoutingTiles)

	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}

	var covBuilds, tileBuilds [][]uint32
	for _, o := range e.covOpts {
		covBuilds = append(covBuilds, o.Cells)
	}
	for _, o := range e.tiles.opts {
		tileBuilds = append(tileBuilds, o.Cells)
	}
	cov, tiles := builtPerCell(covBuilds), builtPerCell(tileBuilds)
	for i, id := range tileIDsOf(gridCells(KindCoverageTile)) {
		if cov[id] != 1 || tiles[id] != 1 {
			t.Errorf("cell %s built: coverage %d times, tile %d times", gridCells(KindCoverageTile)[i].ID(), cov[id], tiles[id])
		}
	}
	if len(cov) != 4 || len(tiles) != 4 {
		t.Errorf("cells built: coverage %v tiles %v", cov, tiles)
	}

	// Both imports ran before the first grid build.
	lastImport, firstGrid := -1, -1
	for i, c := range h.calls {
		switch c.Step {
		case StepOSMImport:
			lastImport = i
		case StepCoverageBuild, StepRoutingTiles:
			if firstGrid < 0 {
				firstGrid = i
			}
		}
	}
	if lastImport < 0 || firstGrid < lastImport {
		t.Fatalf("order of the steps: %v", callOrder(h.calls))
	}

	for _, id := range []string{"st-f1-a", "st-f1-b"} {
		a := h.area(id)
		if a.Pending() || a.LastError != nil || a.WorkingJobID != nil || a.WorkingStep != nil || a.Attempt.Begun() ||
			a.OSMGeneration != 1 || a.DerivedGeneration[FeatureCoverage] != 1 || a.DerivedGeneration[FeatureRoutingBadRouter] != 1 {
			t.Fatalf("%s: pending %v error %v working %v/%v generations %d %v", id, a.Pending(), a.LastError,
				a.WorkingJobID, a.WorkingStep, a.OSMGeneration, a.DerivedGeneration)
		}
	}
	// Every cell is current after the run: built from the inputs of both.
	areas, err := ListAreas(context.Background(), h.tx)
	if err != nil {
		t.Fatal(err)
	}
	env := e.steps.VersionEnv()
	for _, k := range []CellKind{KindCoverageTile, KindRoutingTile} {
		var ids []string
		for _, c := range gridCells(k) {
			ids = append(ids, c.ID())
		}
		st, err := CellsToBuild(context.Background(), h.tx, env, k, ids, areas)
		if err != nil {
			t.Fatal(err)
		}
		if all := st.All(); len(all) != 0 {
			t.Fatalf("%s cells left to build: %v", k, all)
		}
	}
	for _, id := range []string{"st-f1-a", "st-f1-b"} {
		want := []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich, StepDEMDownload, StepCoverageBuild, StepRoutingTiles}
		if got := h.stepsOf(id); !slices.Equal(got, want) {
			t.Fatalf("%s steps %v", id, got)
		}
	}
}

// gridFeatures are the features of the areas of the tests below: map data
// with coverage and routing tiles.
var gridFeatures = []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter}

// callIndex returns the index of the first call of step on area, -1 when
// there is none.
func callIndex(calls []recCall, area string, step StepID) int {
	return slices.IndexFunc(calls, func(c recCall) bool { return c.Area == area && c.Step == step })
}

// While an area waits for the grid pass the run still holds it: its row
// names the run with the waiting mark, and an admin action that a running
// attempt refuses is refused.
func TestReconcile_WaitingAreaStaysHeldByTheRun(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-gp-a", gridFeatures...)
	h.addArea("rc-gp-b", gridFeatures...)
	checked := false
	h.override[StepOSMImport] = func(ctx context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "rc-gp-b" {
			checked = true
			a := h.area("rc-gp-a")
			if a.WorkingJobID == nil || *a.WorkingJobID != h.jobID || a.WorkingStep == nil || *a.WorkingStep != workingWaiting {
				t.Errorf("waiting area: working %v step %v", a.WorkingJobID, a.WorkingStep)
			}
			if _, err := RequestDelete(ctx, h.tx, "rc-gp-a", ActionOptions{}); !errors.Is(err, ErrAreaWorking) {
				t.Errorf("delete of the waiting area = %v, want ErrAreaWorking", err)
			}
		}
		return StepResult{Wrote: true}, nil
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !checked {
		t.Fatal("the second area did not import")
	}
	// Both imports before the grid steps of either area; one unit per area
	// and pass.
	if callIndex(h.calls, "rc-gp-b", StepOSMImport) > callIndex(h.calls, "rc-gp-a", StepCoverageBuild) {
		t.Fatalf("order %v", callOrder(h.calls))
	}
	if want := []string{"rc-gp-a", "rc-gp-b", "rc-gp-a", "rc-gp-b"}; !slices.Equal(h.rep.units, want) {
		t.Fatalf("units %v, want %v", h.rep.units, want)
	}
	for _, id := range []string{"rc-gp-a", "rc-gp-b"} {
		if a := h.area(id); a.Pending() || a.WorkingJobID != nil || a.WorkingStep != nil {
			t.Fatalf("%s: pending %v working %v/%v", id, a.Pending(), a.WorkingJobID, a.WorkingStep)
		}
	}
}

// A failing map-data step skips the grid steps that depend on it; a grid
// step that does not (segments) still runs in the grid pass, and the other
// area is applied.
func TestReconcile_MapDataFailureSkipsTheDependentGridSteps(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-gp-a", AllFeatures...)
	h.addArea("rc-gp-b", AllFeatures...)
	h.override[StepOSMImport] = func(_ context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "rc-gp-a" {
			return StepResult{}, &StepError{Code: CodeStepFailed, Message: "import broke"}
		}
		return StepResult{Wrote: true}, nil
	}
	err := h.run(context.Background(), tasks.TriggerManual)
	if af, ok := errors.AsType[*areasFailedError](err); !ok || af.failed != 1 || af.total != 2 {
		t.Fatalf("run = %v", err)
	}
	if got, want := h.stepsOf("rc-gp-a"), []StepID{StepSourceFetch, StepOSMImport, StepDEMDownload, StepBRouterSegments}; !slices.Equal(got, want) {
		t.Fatalf("failed area steps %v, want %v", got, want)
	}
	// The other area shares the bbox: the elevation cell and the segment
	// are present already.
	if got, want := h.stepsOf("rc-gp-b"), []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich, StepCoverageBuild, StepRoutingTiles}; !slices.Equal(got, want) {
		t.Fatalf("other area steps %v, want %v", got, want)
	}
	if callIndex(h.calls, "rc-gp-b", StepOSMImport) > callIndex(h.calls, "rc-gp-a", StepBRouterSegments) {
		t.Fatalf("order %v", callOrder(h.calls))
	}
	a := h.area("rc-gp-a")
	if a.LastError == nil || a.LastError.Step != string(StepOSMImport) || a.NextAttemptAt == nil ||
		a.WorkingJobID != nil || a.WorkingStep != nil || !a.Attempt.IsDone(string(StepBRouterSegments)) {
		t.Fatalf("failed area: error %+v next %v working %v/%v attempt %+v", a.LastError, a.NextAttemptAt,
			a.WorkingJobID, a.WorkingStep, a.Attempt)
	}
	if b := h.area("rc-gp-b"); b.Pending() || b.LastError != nil {
		t.Fatalf("other area: pending %v error %+v", b.Pending(), b.LastError)
	}
}

// A run stopped before the grid pass releases the waiting areas: without
// an error, with their attempt and manual marker, so that the next run
// continues them with their grid steps alone. A waiting area whose map-data
// steps failed records that failure, not the stop.
func TestReconcile_StopBeforeTheGridPassReleasesWaitingAreas(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		code  string // last_error of the area being imported at the stop
	}{
		{"shutdown", tasks.ErrCauseShutdown, ""},
		{"cancelled", tasks.ErrCauseCancelled, CodeCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecHarness(t)
			h.addArea("rc-gp-a", gridFeatures...)
			h.addArea("rc-gp-b", gridFeatures...)
			h.addArea("rc-gp-c", gridFeatures...)
			// Area b has an elevation cell of its own, which fails.
			h.exec(`UPDATE geo_areas SET min_lon = 12.2, max_lon = 12.8 WHERE id = 'rc-gp-b'`)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			h.override[StepDEMDownload] = func(ctx context.Context, in StepInput) (StepResult, error) {
				if in.Area.ID == "rc-gp-b" {
					return StepResult{}, &StepError{Code: CodeCellsFailed, Message: "elevation broke"}
				}
				return h.defaultStep(ctx, StepDEMDownload, in)
			}
			h.override[StepOSMImport] = func(ctx context.Context, in StepInput) (StepResult, error) {
				if in.Area.ID == "rc-gp-c" {
					cancel(tc.cause)
					return StepResult{}, ctx.Err()
				}
				return StepResult{Wrote: true}, nil
			}
			if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tc.cause) {
				t.Fatalf("run = %v", err)
			}
			for _, id := range []string{"rc-gp-a", "rc-gp-b"} {
				if slices.Contains(h.stepsOf(id), StepCoverageBuild) {
					t.Fatalf("%s built after the stop: %v", id, h.stepsOf(id))
				}
			}
			a := h.area("rc-gp-a")
			wantDone := []string{string(StepSourceFetch), string(StepOSMImport), string(StepOSMEnrich), string(StepDEMDownload)}
			if a.LastError != nil || a.NextAttemptAt != nil || a.WorkingJobID != nil || a.WorkingStep != nil ||
				a.ManualRequestedAt == nil || !a.Pending() || !slices.Equal(a.Attempt.Done, wantDone) {
				t.Fatalf("released area: error %+v next %v working %v/%v marker %v done %v", a.LastError, a.NextAttemptAt,
					a.WorkingJobID, a.WorkingStep, a.ManualRequestedAt, a.Attempt.Done)
			}
			b := h.area("rc-gp-b")
			if b.LastError == nil || b.LastError.Code != CodeCellsFailed || b.LastError.Step != string(StepDEMDownload) ||
				b.NextAttemptAt == nil || b.WorkingJobID != nil || b.ManualRequestedAt != nil {
				t.Fatalf("waiting area with a failure: error %+v next %v working %v marker %v", b.LastError,
					b.NextAttemptAt, b.WorkingJobID, b.ManualRequestedAt)
			}
			c := h.area("rc-gp-c")
			if c.WorkingJobID != nil || (tc.code == "" && c.LastError != nil) ||
				(tc.code != "" && (c.LastError == nil || c.LastError.Code != tc.code)) {
				t.Fatalf("stopped area: error %+v working %v", c.LastError, c.WorkingJobID)
			}

			// The next run continues the released area with its grid steps.
			delete(h.override, StepOSMImport)
			if err := h.run(context.Background(), tasks.TriggerManual); err != nil && tc.code == "" {
				t.Fatalf("next run: %v", err)
			}
			if got := h.stepsOf("rc-gp-a"); !slices.Equal(got, []StepID{StepCoverageBuild, StepRoutingTiles}) {
				t.Fatalf("released area in the next run: %v", got)
			}
			if a := h.area("rc-gp-a"); a.Pending() || a.LastError != nil {
				t.Fatalf("released area after the next run: pending %v error %+v", a.Pending(), a.LastError)
			}
		})
	}
}

// The time limit covers both passes of an area: the grid pass runs on what
// is left. An area that runs out of time in the grid pass ends with timeout;
// the areas still waiting are released and a run is requested for them.
func TestReconcile_TimeoutInTheGridPassReleasesTheOthers(t *testing.T) {
	h := newRecHarness(t)
	h.limiter = fixedLimit(time.Hour)
	h.addArea("rc-gp-a", gridFeatures...)
	h.addArea("rc-gp-b", gridFeatures...)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	h.override[StepOSMEnrich] = func(_ context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "rc-gp-a" {
			time.Sleep(20 * time.Millisecond) // the clock of the area runs
		}
		return StepResult{Wrote: true}, nil
	}
	h.override[StepCoverageBuild] = func(ctx context.Context, in StepInput) (StepResult, error) {
		cancel(tasks.ErrCauseTimeout)
		return StepResult{}, ctx.Err()
	}
	if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tasks.ErrCauseTimeout) {
		t.Fatalf("run = %v", err)
	}
	if want := []string{"rc-gp-a", "rc-gp-b", "rc-gp-a"}; !slices.Equal(h.rep.units, want) {
		t.Fatalf("units %v, want %v", h.rep.units, want)
	}
	if l := h.rep.limits; l[0] != time.Hour || l[2] > time.Hour-20*time.Millisecond || l[2] <= 0 {
		t.Fatalf("limits %v", l)
	}
	a := h.area("rc-gp-a")
	if a.LastError == nil || a.LastError.Code != CodeTimeout || a.LastError.Step != string(StepCoverageBuild) {
		t.Fatalf("timed out area: %+v", a.LastError)
	}
	b := h.area("rc-gp-b")
	if b.LastError != nil || b.WorkingJobID != nil || b.ManualRequestedAt == nil || !b.Attempt.IsDone(string(StepOSMImport)) {
		t.Fatalf("released area: error %+v working %v marker %v attempt %+v", b.LastError, b.WorkingJobID,
			b.ManualRequestedAt, b.Attempt)
	}
	if len(h.requests) != 1 || h.requests[0].mode != tasks.Manual {
		t.Fatalf("requests %v", h.requests)
	}
}

// remainingLimit: no limit stays none, MaxRuntime stays MaxRuntime, a used
// up limit is the smallest one.
func TestAreaRun_RemainingLimit(t *testing.T) {
	start := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		limit, after, want time.Duration
	}{
		{time.Hour, 20 * time.Minute, 40 * time.Minute},
		{time.Hour, 2 * time.Hour, time.Nanosecond},
		{tasks.NoLimit, 2 * time.Hour, tasks.NoLimit},
		{0, 2 * time.Hour, 0},
	} {
		run := &areaRun{limit: tc.limit, unitStart: start}
		if got := run.remainingLimit(start.Add(tc.after)); got != tc.want {
			t.Errorf("limit %v after %v = %v, want %v", tc.limit, tc.after, got, tc.want)
		}
	}
}

// The grid pass finishes the areas the run started also when the
// maintenance window closed during the map-data pass.
func TestReconcile_GridPassIgnoresTheWindow(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-gp-a", gridFeatures...)
	h.exec(`UPDATE geo_areas SET manual_requested_at = NULL WHERE id = 'rc-gp-a'`)
	h.override[StepDEMDownload] = func(ctx context.Context, in StepInput) (StepResult, error) {
		h.window = false
		return h.defaultStep(ctx, StepDEMDownload, in)
	}
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("rc-gp-a"); !slices.Contains(got, StepRoutingTiles) {
		t.Fatalf("steps %v", got)
	}
	if a := h.area("rc-gp-a"); a.Pending() {
		t.Fatalf("area still pending")
	}
}

// An area without grid work in this pass (a refresh without a pending
// revision under the manual policy, an area without grid features) is
// finished in the map-data pass and never waits.
func TestReconcile_AreaWithoutGridWorkEndsInTheMapDataPass(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-gp-osm", FeatureOSMData, FeatureElevation)
	h.addArea("rc-gp-grid", gridFeatures...)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := []string{"rc-gp-grid", "rc-gp-osm", "rc-gp-grid"}; !slices.Equal(h.rep.units, want) {
		t.Fatalf("units %v, want %v", h.rep.units, want)
	}

	h.exec(`UPDATE geo_areas SET refresh_requested_at = now(), manual_requested_at = now() WHERE id = 'rc-gp-grid'`)
	h.rep.units = nil
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("refresh run: %v", err)
	}
	if want := []string{"rc-gp-grid"}; !slices.Equal(h.rep.units, want) {
		t.Fatalf("refresh units %v, want %v", h.rep.units, want)
	}
	if got := h.stepsOf("rc-gp-grid"); slices.Contains(got, StepCoverageBuild) || !slices.Contains(got, StepOSMImport) {
		t.Fatalf("refresh steps %v", got)
	}
}

// The next run start releases an area of a killed run that waited for the
// grid pass without marking it interrupted (no step of it ran); the area
// whose step ran is interrupted.
func TestReleaseStaleAreas_WaitingAreaIsNotInterrupted(t *testing.T) {
	h := newRecHarness(t)
	killed := h.newJob("geodata.reconcile", "failed", "interrupted", time.Now().Add(-2*time.Hour))
	h.addArea("rc-gp-wait", gridFeatures...)
	h.addArea("rc-gp-busy", gridFeatures...)
	h.exec(`UPDATE geo_areas SET working_job_id = $2, working_step = $3 WHERE id = $1`, "rc-gp-wait", killed, workingWaiting)
	h.exec(`UPDATE geo_areas SET working_job_id = $2, working_step = 'osm_import' WHERE id = $1`, "rc-gp-busy", killed)
	if n, err := ReleaseStaleAreas(context.Background(), h.tx); err != nil || n != 2 {
		t.Fatalf("released %d, %v", n, err)
	}
	w := h.area("rc-gp-wait")
	if w.LastError != nil || w.WorkingJobID != nil || w.WorkingStep != nil || w.ManualRequestedAt == nil {
		t.Fatalf("waiting area: error %+v working %v/%v marker %v", w.LastError, w.WorkingJobID, w.WorkingStep, w.ManualRequestedAt)
	}
	b := h.area("rc-gp-busy")
	if b.LastError == nil || b.LastError.Code != CodeInterrupted || b.LastError.Step != string(StepOSMImport) {
		t.Fatalf("busy area: error %+v", b.LastError)
	}
}

// The steps of the two passes are ApplySteps, in its order.
func TestPassSteps_SplitApplySteps(t *testing.T) {
	if got := slices.Concat(passSteps(false), passSteps(true)); !slices.Equal(got, ApplySteps) {
		t.Fatalf("passes %v, want %v", got, ApplySteps)
	}
	if !slices.Equal(passSteps(true), gridSteps) {
		t.Fatalf("grid pass %v", passSteps(true))
	}
}
