package geodata

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// infoPhase sets an informational message, as the cleanup phase does when
// it keeps files.
func infoPhase(_ context.Context, rep tasks.Reporter, _ map[CellKind]bool) (bool, error) {
	rep.SetMessage(MessageCleanupFilesKept, map[string]any{"cells": "routing_tile/46_10", "count": 1, "detail": "busy"})
	return false, nil
}

// lastMessage returns the last message the run set.
func (r *recReporter) lastMessage(t *testing.T) recMessage {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.msgs) == 0 {
		t.Fatal("no message set")
	}
	return r.msgs[len(r.msgs)-1]
}

// failCoverage makes the coverage step of every area fail.
func failCoverage(h *recHarness) {
	h.override[StepCoverageBuild] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, &StepError{Code: "coverage_failed", Message: "boom"}
	}
}

func runWithPhases(h *recHarness, ctx context.Context, phases ...RunPhase) error {
	cfg := h.reconciler().cfg
	cfg.Phases = phases
	h.calls = nil
	return NewReconciler(cfg).Run(ctx, tasks.RunContext{JobID: h.jobID, Reporter: h.rep, TriggeredBy: tasks.TriggerSchedule})
}

// Failed areas end the run with areas_failed, also after an informational
// message of a later phase; the error text stays.
func TestReconcile_FailedAreasSetTheFailureMessage(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-msg-fail", AllFeatures...)
	h.addArea("rc-msg-ok", FeatureElevation)
	failCoverage(h)
	err := runWithPhases(h, context.Background(), infoPhase)
	if err == nil || !strings.Contains(err.Error(), "geodata: 1 of 2 areas failed") {
		t.Fatalf("run error = %v", err)
	}
	m := h.rep.lastMessage(t)
	if m.code != MessageAreasFailed || !maps.Equal(m.params, map[string]any{"failed": 1, "total": 2}) {
		t.Fatalf("message = %+v", m)
	}
}

// A failed landmark preprocessing ends the run with landmarks_failed and
// the failures on the same tiles.
func TestReconcile_FailedLandmarksSetTheFailureMessage(t *testing.T) {
	e := newStepEnv(t)
	setTileRow(t, e.h.tx, "46_10", "v1")
	lm := &fakeLandmarks{err: errors.New("out of memory")}
	err := runWithPhases(e.h, context.Background(), infoPhase, e.steps.LandmarksPhase(lm))
	if err == nil || stepCode(err) != CodeLandmarksFailed || len(lm.opts) != 1 {
		t.Fatalf("run error = %v, landmark runs %d", err, len(lm.opts))
	}
	m := e.h.rep.lastMessage(t)
	if m.code != MessageLandmarksFailed || !maps.Equal(m.params, map[string]any{"failures": 1}) {
		t.Fatalf("message = %+v", m)
	}
	// The next night it fails again: the count follows the backoff counter.
	ageLandmarkFailure(t, e.h.tx, 13*time.Hour)
	if err := runWithPhases(e.h, context.Background(), e.steps.LandmarksPhase(lm)); err == nil || len(lm.opts) != 2 {
		t.Fatalf("second run error = %v, landmark runs %d", err, len(lm.opts))
	}
	m = e.h.rep.lastMessage(t)
	row, _ := landmarksRow(t, e.h.tx)
	if m.code != MessageLandmarksFailed || m.params["failures"] != 2 || landmarkFailures(row.Error) != 2 {
		t.Fatalf("message = %+v, row failures %d", m, landmarkFailures(row.Error))
	}
}

// Failed areas and a failed landmark preprocessing: areas_failed, marked
// with landmarks_failed.
func TestReconcile_FailedAreasAndLandmarksSetAreasFailed(t *testing.T) {
	e := newStepEnv(t)
	setTileRow(t, e.h.tx, "46_10", "v1")
	e.h.addArea("rc-msg-both", AllFeatures...)
	failCoverage(e.h)
	lm := &fakeLandmarks{err: errors.New("out of memory")}
	err := runWithPhases(e.h, context.Background(), infoPhase, e.steps.LandmarksPhase(lm))
	if err == nil || !strings.Contains(err.Error(), "1 of 1 areas failed") || !strings.Contains(err.Error(), CodeLandmarksFailed) {
		t.Fatalf("run error = %v", err)
	}
	m := e.h.rep.lastMessage(t)
	if m.code != MessageAreasFailed || !maps.Equal(m.params, map[string]any{"failed": 1, "total": 1, "landmarks_failed": true}) {
		t.Fatalf("message = %+v", m)
	}
}

// A failure without a message key of its own removes the informational
// message, so that the error text stands for the run.
func TestReconcile_OtherFailureRemovesTheInfoMessage(t *testing.T) {
	h := newRecHarness(t)
	broken := func(context.Context, tasks.Reporter, map[CellKind]bool) (bool, error) {
		return false, errors.New("phase broke")
	}
	if err := runWithPhases(h, context.Background(), infoPhase, broken); err == nil {
		t.Fatal("run did not fail")
	}
	if m := h.rep.lastMessage(t); m.code != "" || m.params != nil {
		t.Fatalf("message = %+v", m)
	}
}

// A successful run keeps its informational message; a stopped run leaves
// the message alone (the engine's code takes precedence).
func TestReconcile_SuccessAndStopKeepTheInfoMessage(t *testing.T) {
	h := newRecHarness(t)
	if err := runWithPhases(h, context.Background(), infoPhase); err != nil {
		t.Fatal(err)
	}
	if m := h.rep.lastMessage(t); m.code != MessageCleanupFilesKept {
		t.Fatalf("success message = %+v", m)
	}

	h.rep.msgs = nil
	h.addArea("rc-msg-stop", FeatureOSMData)
	ctx, cancel := context.WithCancelCause(context.Background())
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		if _, err := infoPhase(ctx, h.rep, nil); err != nil {
			return StepResult{}, err
		}
		cancel(tasks.ErrCauseCancelled)
		return StepResult{}, context.Canceled
	}
	if err := runWithPhases(h, ctx); !errors.Is(err, tasks.ErrCauseCancelled) {
		t.Fatalf("run error = %v", err)
	}
	if m := h.rep.lastMessage(t); m.code != MessageCleanupFilesKept || len(h.rep.msgs) != 1 {
		t.Fatalf("stop messages = %+v", h.rep.msgs)
	}
}
