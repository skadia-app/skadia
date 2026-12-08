package geodata

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// inRun returns ctx as the landmark phase sees it in the closing work of a
// reconcile run described by pr.
func inRun(ctx context.Context, pr phaseRun) context.Context {
	pr.final = true
	return context.WithValue(ctx, phaseRunKey{}, &pr)
}

// outdatedLandmarks seeds a tile and a landmark row computed for an older
// version of it.
func outdatedLandmarks(t *testing.T, q Querier) {
	t.Helper()
	setTileRow(t, q, "46_10", "v1")
	old := "older"
	origin := OriginBuild
	if err := UpsertArtifacts(context.Background(), q, []Artifact{{Kind: KindRoutingLandmarks, Cell: LandmarksCell,
		State: ArtifactPresent, Origin: &origin, InputVersion: &old}}); err != nil {
		t.Fatal(err)
	}
}

// Work the run did not cause itself waits for an automatic run inside the
// maintenance window; tiles written or deleted in the run are computed at
// once.
func TestLandmarksPhase_WaitsForTheMaintenanceWindow(t *testing.T) {
	e := newStepEnv(t)
	outdatedLandmarks(t, e.h.tx)
	lm := &fakeLandmarks{}
	phase := e.steps.LandmarksPhase(lm)
	call := func(pr phaseRun, wrote map[CellKind]bool) bool {
		t.Helper()
		w, err := phase(inRun(context.Background(), pr), e.h.rep, wrote)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}

	if call(phaseRun{automatic: false, windowOpen: true}, map[CellKind]bool{}) || len(lm.opts) != 0 {
		t.Fatal("an admin run computed landmark data it did not cause")
	}
	if call(phaseRun{automatic: true, windowOpen: false}, map[CellKind]bool{}) || len(lm.opts) != 0 {
		t.Fatal("an automatic run outside the window computed the landmark data")
	}
	if !call(phaseRun{automatic: false, windowOpen: false}, map[CellKind]bool{KindRoutingTile: true}) || len(lm.opts) != 1 {
		t.Fatal("tiles written in an admin run outside the window: no landmark run")
	}
	setTileRow(t, e.h.tx, "46_10", "v2")
	if !call(phaseRun{automatic: true, windowOpen: true}, map[CellKind]bool{}) || len(lm.opts) != 2 {
		t.Fatal("an automatic run in the window left outdated landmark data")
	}
}

// Failures on the same tiles back off exponentially; new tiles reset the
// count, a stop keeps it without backing off, a forced rebuild ignores it.
func TestLandmarksPhase_BacksOffAfterRepeatedFailures(t *testing.T) {
	e := newStepEnv(t)
	setTileRow(t, e.h.tx, "46_10", "v1")
	lm := &fakeLandmarks{err: errors.New("out of memory")}
	phase := e.steps.LandmarksPhase(lm)
	auto := phaseRun{automatic: true, windowOpen: true}
	call := func(pr phaseRun, wrote map[CellKind]bool) {
		t.Helper()
		_, _ = phase(inRun(context.Background(), pr), e.h.rep, wrote)
	}
	failures := func() int {
		t.Helper()
		row, _ := landmarksRow(t, e.h.tx)
		return landmarkFailures(row.Error)
	}

	call(auto, map[CellKind]bool{KindRoutingTile: true})
	if len(lm.opts) != 1 || failures() != 1 {
		t.Fatalf("first failure: runs %d failures %d", len(lm.opts), failures())
	}
	// Right after the failure: no retry, also when a run wrote the same
	// tiles again.
	call(auto, map[CellKind]bool{})
	call(auto, map[CellKind]bool{KindRoutingTile: true})
	if len(lm.opts) != 1 {
		t.Fatalf("retried at once: runs %d", len(lm.opts))
	}
	// The next night: retried, fails a second time.
	ageLandmarkFailure(t, e.h.tx, 13*time.Hour)
	call(auto, map[CellKind]bool{})
	if len(lm.opts) != 2 || failures() != 2 {
		t.Fatalf("second failure: runs %d failures %d", len(lm.opts), failures())
	}
	// Two failures: the next night is skipped, the one after is not.
	ageLandmarkFailure(t, e.h.tx, 25*time.Hour)
	call(auto, map[CellKind]bool{})
	if len(lm.opts) != 2 {
		t.Fatalf("retried after one night: runs %d", len(lm.opts))
	}
	// The admin's forced rebuild ignores the backoff.
	call(phaseRun{forcedTiles: true}, map[CellKind]bool{KindRoutingTile: true})
	if len(lm.opts) != 3 || failures() != 3 {
		t.Fatalf("forced: runs %d failures %d", len(lm.opts), failures())
	}
	ageLandmarkFailure(t, e.h.tx, 85*time.Hour) // four nights
	ctx, cancel := context.WithCancelCause(context.Background())
	lm.cancel = cancel
	_, _ = phase(inRun(ctx, auto), e.h.rep, map[CellKind]bool{})
	lm.cancel = nil
	if row, _ := landmarksRow(t, e.h.tx); len(lm.opts) != 4 || row.Error.Code != CodeLandmarksStopped || failures() != 3 {
		t.Fatalf("stopped: runs %d row %+v", len(lm.opts), row.Error)
	}
	// A stop is no failure: the next run continues at once.
	lm.err = nil
	call(auto, map[CellKind]bool{})
	if len(lm.opts) != 5 || lm.opts[4].Fresh {
		t.Fatalf("after the stop: runs %d", len(lm.opts))
	}
	if row, _ := landmarksRow(t, e.h.tx); row.State != ArtifactPresent || row.Error != nil {
		t.Fatalf("success: row %+v", row)
	}

	// New tiles reset the count: a failure on them retries the next night.
	lm.err = errors.New("again")
	setTileRow(t, e.h.tx, "46_10", "v2")
	call(auto, map[CellKind]bool{})
	if failures() != 1 {
		t.Fatalf("failures on new tiles %d", failures())
	}
	setTileRow(t, e.h.tx, "46_10", "v3")
	call(auto, map[CellKind]bool{})
	if len(lm.opts) != 7 || failures() != 1 {
		t.Fatalf("changed tiles after a failure: runs %d failures %d", len(lm.opts), failures())
	}
}

func TestLandmarkRetryAt(t *testing.T) {
	at := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	failed := &ErrorInfo{Code: CodeLandmarksFailed, At: &at}
	for n, nights := range map[int]int{1: 1, 2: 2, 3: 4, 4: 8, 5: 16, 6: 16, 40: 16} {
		got, wait := landmarkRetryAt(failed, n)
		want := at.Add(time.Duration(nights)*24*time.Hour - landmarkBackoffSlack)
		if !wait || !got.Equal(want) {
			t.Errorf("%d failures: %v %v, want %v", n, got, wait, want)
		}
	}
	if _, wait := landmarkRetryAt(failed, 0); wait {
		t.Error("no failure waits")
	}
	if _, wait := landmarkRetryAt(&ErrorInfo{Code: CodeLandmarksStopped, At: &at}, 3); wait {
		t.Error("a stopped attempt waits")
	}
}

// The run tells its closing work how it was started, whether the window
// was open and whether an admin's forced rebuild wrote routing tiles.
func TestReconcile_PhasesLearnHowTheRunStarted(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-forced", FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	h.exec(`UPDATE geo_areas SET requested_ops = '{rebuild}' WHERE id = 'rc-forced'`)
	var seen []phaseRun
	cfg := h.reconciler().cfg
	cfg.Phases = []RunPhase{func(ctx context.Context, _ tasks.Reporter, _ map[CellKind]bool) (bool, error) {
		if pr := phaseRunOf(ctx); pr != nil {
			seen = append(seen, *pr)
		}
		return false, nil
	}}
	h.window = false
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep,
		TriggeredBy: tasks.TriggerManual}); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.window = true
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, Reporter: h.rep,
		TriggeredBy: tasks.TriggerSchedule}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(seen) != 2 {
		t.Fatalf("seen %+v", seen)
	}
	if s := seen[0]; s.automatic || s.windowOpen || !s.forcedTiles {
		t.Fatalf("admin run with a forced rebuild: %+v", s)
	}
	if s := seen[1]; !s.automatic || !s.windowOpen || s.forcedTiles {
		t.Fatalf("scheduled run without work: %+v", s)
	}
}
