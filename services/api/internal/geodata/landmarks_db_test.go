package geodata

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeLandmarks records the landmark runs.
type fakeLandmarks struct {
	opts []routing.LandmarkOptions
	err  error
	// cancel, when set, stops the run during the preprocessing.
	cancel context.CancelCauseFunc
}

func (f *fakeLandmarks) RebuildLandmarks(_ context.Context, _ *pgxpool.Pool, o routing.LandmarkOptions) (int, error) {
	f.opts = append(f.opts, o)
	if f.cancel != nil {
		f.cancel(tasks.ErrCauseShutdown)
		return 0, context.Canceled
	}
	return 16, f.err
}

func landmarksRow(t *testing.T, q Querier) (Artifact, bool) {
	t.Helper()
	rows, err := ListArtifacts(context.Background(), q, KindRoutingLandmarks, []string{LandmarksCell})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := rows[LandmarksCell]
	return r, ok
}

func setTileRow(t *testing.T, q Querier, cell, version string) {
	t.Helper()
	a := Artifact{Kind: KindRoutingTile, Cell: cell, State: ArtifactPresent}
	if version != "" {
		a.InputVersion = &version
	}
	if err := UpsertArtifacts(context.Background(), q, []Artifact{a}); err != nil {
		t.Fatal(err)
	}
}

func TestLandmarksPhase_RunsWhenNeededAndRecordsTheRow(t *testing.T) {
	e := newStepEnv(t)
	lm := &fakeLandmarks{}
	phase := e.steps.LandmarksPhase(lm)
	ctx := context.Background()
	call := func(wrote map[CellKind]bool) (bool, error) {
		t.Helper()
		return phase(ctx, e.h.rep, wrote)
	}

	// No tile: nothing to compute, even after a tile step wrote.
	if w, err := call(map[CellKind]bool{KindRoutingTile: true}); w || err != nil || len(lm.opts) != 0 {
		t.Fatalf("no tiles: %v %v runs %d", w, err, len(lm.opts))
	}
	// Tiles from before the versions and no row: the landmark data of the
	// installation counts as current.
	setTileRow(t, e.h.tx, "46_10", "")
	if w, err := call(map[CellKind]bool{}); w || err != nil || len(lm.opts) != 0 {
		t.Fatalf("legacy tiles: %v %v runs %d", w, err, len(lm.opts))
	}
	// A tile written in this run: the phase runs and records the row.
	wrote := map[CellKind]bool{KindRoutingTile: true}
	if w, err := call(wrote); !w || err != nil || len(lm.opts) != 1 {
		t.Fatalf("tile written: %v %v runs %d", w, err, len(lm.opts))
	}
	if o := lm.opts[0]; o.TileDir != e.dirs.Routing || !o.Fresh || o.CacheBytes <= 0 {
		t.Fatalf("options %+v", o)
	}
	if !wrote[KindRoutingLandmarks] {
		t.Fatal("landmarks not reported as written")
	}
	row, ok := landmarksRow(t, e.h.tx)
	if !ok || row.State != ArtifactPresent || row.InputVersion == nil || row.BuiltAt == nil {
		t.Fatalf("row %+v", row)
	}
	if !slices.Contains(e.h.rep.units, PhaseLandmarks) {
		t.Fatalf("units %v", e.h.rep.units)
	}
	// Nothing changed since: no run.
	if w, err := call(map[CellKind]bool{}); w || err != nil || len(lm.opts) != 1 {
		t.Fatalf("current: %v %v runs %d", w, err, len(lm.opts))
	}
	// A tile changed in an earlier run (its version differs): outdated.
	setTileRow(t, e.h.tx, "46_10", "v2")
	if w, err := call(map[CellKind]bool{}); !w || err != nil || len(lm.opts) != 2 {
		t.Fatalf("outdated: %v %v runs %d", w, err, len(lm.opts))
	}
}

// Without a row, a versioned tile makes the phase run (a tile was built
// since the versions were recorded).
func TestLandmarksPhase_MissingRowWithVersionedTiles(t *testing.T) {
	e := newStepEnv(t)
	lm := &fakeLandmarks{}
	setTileRow(t, e.h.tx, "46_10", "v1")
	if w, err := e.steps.LandmarksPhase(lm)(context.Background(), e.h.rep, map[CellKind]bool{}); !w || err != nil || len(lm.opts) != 1 {
		t.Fatalf("%v %v runs %d", w, err, len(lm.opts))
	}
}

// A failure is recorded on the row with the version it was computing; the
// next attempt reuses the checkpoints only while the tiles are the same.
func TestLandmarksPhase_FailureIsRecorded(t *testing.T) {
	e := newStepEnv(t)
	setTileRow(t, e.h.tx, "46_10", "v1")
	lm := &fakeLandmarks{err: errors.New("out of memory")}
	phase := e.steps.LandmarksPhase(lm)
	w, err := phase(context.Background(), e.h.rep, map[CellKind]bool{KindRoutingTile: true})
	if !w || stepCode(err) != CodeLandmarksFailed {
		t.Fatalf("failure: %v %v", w, err)
	}
	row, _ := landmarksRow(t, e.h.tx)
	if row.State != ArtifactFailed || row.Error == nil || row.Error.Code != CodeLandmarksFailed || row.InputVersion == nil {
		t.Fatalf("row %+v", row)
	}
	if n := landmarkFailures(row.Error); n != 1 {
		t.Fatalf("failures %d", n)
	}
	// Same tiles: the next attempt, a night later, resumes.
	ageLandmarkFailure(t, e.h.tx, 13*time.Hour)
	lm.err = nil
	if w, err := phase(context.Background(), e.h.rep, map[CellKind]bool{}); !w || err != nil || lm.opts[1].Fresh {
		t.Fatalf("retry: %v %v fresh %v", w, err, lm.opts[1].Fresh)
	}
	// A failure after which the tiles changed starts afresh.
	lm.err = errors.New("again")
	if _, err := phase(context.Background(), e.h.rep, map[CellKind]bool{KindRoutingTile: true}); err == nil {
		t.Fatal("no error")
	}
	setTileRow(t, e.h.tx, "46_10", "v2")
	lm.err = nil
	if _, err := phase(context.Background(), e.h.rep, map[CellKind]bool{}); err != nil || !lm.opts[3].Fresh {
		t.Fatalf("changed tiles: %v fresh %v", err, lm.opts[3].Fresh)
	}
}

// A stop during the preprocessing marks the row failed (the tiles may be
// half rewritten), so that the next run computes it again.
func TestLandmarksPhase_StopMarksTheRowFailed(t *testing.T) {
	e := newStepEnv(t)
	setTileRow(t, e.h.tx, "46_10", "v1")
	ctx, cancel := context.WithCancelCause(context.Background())
	lm := &fakeLandmarks{cancel: cancel}
	w, err := e.steps.LandmarksPhase(lm)(ctx, e.h.rep, map[CellKind]bool{KindRoutingTile: true})
	if !w || err != nil {
		t.Fatalf("stopped: %v %v", w, err)
	}
	row, _ := landmarksRow(t, e.h.tx)
	if row.State != ArtifactFailed || row.Error.Code != CodeLandmarksStopped {
		t.Fatalf("row %+v", row)
	}
}

// Without a landmark builder or a routing directory the phase does nothing.
func TestLandmarksPhase_Unavailable(t *testing.T) {
	e := newStepEnv(t)
	setTileRow(t, e.h.tx, "46_10", "v1")
	if w, err := e.steps.LandmarksPhase(nil)(context.Background(), e.h.rep, map[CellKind]bool{KindRoutingTile: true}); w || err != nil {
		t.Fatalf("%v %v", w, err)
	}
}

// ---------------------------------------------------------------------------
// Run phases in the reconcile run
// ---------------------------------------------------------------------------

func TestReconcile_PhasesRunAfterTheAreasInOrder(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-phase", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	var log []string
	var seen []map[CellKind]bool
	cfg := h.reconciler().cfg
	cfg.Phases = []RunPhase{
		func(_ context.Context, _ tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
			log = append(log, "first")
			seen = append(seen, maps.Clone(wrote))
			wrote[KindRoutingLandmarks] = true
			return true, nil
		},
		func(_ context.Context, _ tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
			log = append(log, "second")
			seen = append(seen, maps.Clone(wrote))
			return false, nil
		},
	}
	h.calls = nil
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !slices.Equal(log, []string{"first", "second"}) {
		t.Fatalf("phases %v", log)
	}
	// The first phase saw the kinds the steps wrote; the second also what
	// the first added.
	if !seen[0][KindCoverageTile] || !seen[0][KindRoutingTile] || seen[0][KindRoutingLandmarks] || !seen[1][KindRoutingLandmarks] {
		t.Fatalf("wrote seen %v", seen)
	}
	// One bump for the area, one for the phases.
	if len(h.versions) != 2 {
		t.Fatalf("version bumps %v", h.versions)
	}

	// No eligible area: the phases run all the same, with nothing written;
	// a phase that changed nothing bumps nothing; a failing phase fails the
	// run and the next phase still runs.
	log, seen, h.versions = nil, nil, nil
	cfg.Phases[0] = func(_ context.Context, _ tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
		log = append(log, "first")
		seen = append(seen, maps.Clone(wrote))
		return false, errors.New("phase broke")
	}
	err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep})
	if err == nil || !slices.Equal(log, []string{"first", "second"}) || len(seen[0]) != 0 || len(h.versions) != 0 {
		t.Fatalf("idle run: err %v phases %v seen %v bumps %v", err, log, seen, h.versions)
	}
}

func TestReconcile_StoppedRunSkipsThePhases(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-phase-stop", FeatureOSMData)
	ran := false
	cfg := h.reconciler().cfg
	cfg.Phases = []RunPhase{func(context.Context, tasks.Reporter, map[CellKind]bool) (bool, error) {
		ran = true
		return false, nil
	}}
	ctx, cancel := context.WithCancelCause(context.Background())
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		cancel(tasks.ErrCauseShutdown)
		return StepResult{}, context.Canceled
	}
	if err := NewReconciler(cfg).Run(ctx, tasks.RunContext{JobID: h.jobID, Reporter: h.rep}); !errors.Is(err, tasks.ErrCauseShutdown) {
		t.Fatalf("run: %v", err)
	}
	if ran {
		t.Fatal("phase ran in a stopped run")
	}
}

// ---------------------------------------------------------------------------
// Two areas sharing cells
// ---------------------------------------------------------------------------

// Two areas whose bboxes share their cells: the first area's steps build
// the shared coverage cell and tile, the second finds them built from the
// current inputs and builds nothing (it still records its generation); the
// landmark data is computed once, after both.
func TestReconcile_SharedCellsAreBuiltOnceAndLandmarksOnce(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	for _, id := range []string{"st-share-a", "st-share-b"} {
		h.addArea(id, FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	}
	// Import both with the harness's steps, then ask for the derived data
	// of both again without a new import.
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("settle: %v", err)
	}
	h.exec(`DELETE FROM geo_artifacts WHERE kind IN ('coverage_tile', 'routing_tile')`)
	h.exec(`UPDATE geo_areas SET desired_rev = desired_rev + 1, derived_generation = '{}',
	               manual_requested_at = now() - interval '1 hour' WHERE id LIKE 'st-share-%'`)
	for _, id := range []string{"st-share-a", "st-share-b"} {
		if a := h.area(id); a.OSMGeneration != 1 {
			t.Fatalf("%s generation %d", id, a.OSMGeneration)
		}
	}

	cell := Cell{Kind: KindRoutingTile, Lat: 46, Lon: 10} // recBBox holds one 1° cell
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 10}}
	e.tiles.cells = []Cell{cell}
	e.useRealSteps(StepCoverageBuild, StepRoutingTiles)
	lm := &fakeLandmarks{}
	cfg := h.reconciler().cfg
	cfg.Phases = []RunPhase{e.steps.LandmarksPhase(lm)}
	h.calls = nil
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep}); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, id := range []string{"st-share-a", "st-share-b"} {
		if got := h.stepsOf(id); !slices.Equal(got, []StepID{StepCoverageBuild, StepRoutingTiles}) {
			t.Fatalf("%s steps %v", id, got)
		}
		a := h.area(id)
		if a.Pending() || a.DerivedGeneration[FeatureCoverage] != 1 || a.DerivedGeneration[FeatureRoutingBadRouter] != 1 {
			t.Fatalf("%s: pending %v derived %v", id, a.Pending(), a.DerivedGeneration)
		}
	}
	if len(e.covOpts) != 1 || len(e.tiles.opts) != 1 {
		t.Fatalf("builds: coverage %d tiles %d", len(e.covOpts), len(e.tiles.opts))
	}
	if len(lm.opts) != 1 {
		t.Fatalf("landmark runs %d", len(lm.opts))
	}
	for _, k := range []CellKind{KindCoverageTile, KindRoutingTile} {
		rows, _ := ListArtifacts(context.Background(), h.tx, k, nil)
		if r := rows["46_10"]; r.State != ArtifactPresent || r.InputVersion == nil {
			t.Fatalf("%s row %+v", k, r)
		}
	}
	if row, ok := landmarksRow(t, h.tx); !ok || row.State != ArtifactPresent {
		t.Fatalf("landmarks row %+v", row)
	}

	// A second run with nothing to do computes nothing again.
	h.exec(`UPDATE geo_areas SET desired_rev = desired_rev + 1, manual_requested_at = now() - interval '1 hour'
	         WHERE id LIKE 'st-share-%'`)
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(e.covOpts) != 1 || len(e.tiles.opts) != 1 || len(lm.opts) != 1 {
		t.Fatalf("second run builds: coverage %d tiles %d landmarks %d", len(e.covOpts), len(e.tiles.opts), len(lm.opts))
	}
}

// PrepareRun removes the temporary tile and checkpoint files a killed build
// or landmark run left in the routing directory; complete checkpoints stay.
func TestSteps_PrepareRunRemovesRoutingTemps(t *testing.T) {
	e := newStepEnv(t)
	started := time.Now()
	old := started.Add(-time.Hour)
	mk := func(name string) string {
		t.Helper()
		p := filepath.Join(e.dirs.Routing, name)
		if err := os.WriteFile(p, make([]byte, 32), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stale := []string{mk("tile_46_10.bin.tmp"), mk("lm_ckpt_123.tmp")}
	kept := []string{mk("tile_46_10.bin"), mk("landmark_checkpoint_S0_L00.bin")}
	e.steps.PrepareRun(context.Background(), started)
	for _, p := range stale {
		if !fileGone(t, p) {
			t.Errorf("%s not removed", p)
		}
	}
	for _, p := range kept {
		if fileGone(t, p) {
			t.Errorf("%s removed", p)
		}
	}
}

// ageLandmarkFailure moves the time of the landmark row's failure back by d.
func ageLandmarkFailure(t *testing.T, q Querier, d time.Duration) {
	t.Helper()
	if _, err := q.Exec(context.Background(), `UPDATE geo_artifacts
		SET error = jsonb_set(error, '{at}', to_jsonb((error->>'at')::timestamptz - $1::float8 * interval '1 second'))
		WHERE kind = 'routing_landmarks'`, d.Seconds()); err != nil {
		t.Fatal(err)
	}
}
