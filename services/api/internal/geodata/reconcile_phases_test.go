package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestReconcilePhasesKeepOrderAfterErrors(t *testing.T) {
	firstErr, lastErr := errors.New("first phase failed"), errors.New("last phase failed")
	var calls []string
	pr := &phaseRun{automatic: true, windowOpen: true, forcedTiles: true}
	phase := func(name string, err error) RunPhase {
		return func(ctx context.Context, _ tasks.Reporter, _ map[CellKind]bool) (bool, error) {
			if got := phaseRunOf(ctx); got != pr || !got.maintenance() || !got.forced() {
				t.Fatalf("phase %s received a different run context: %+v", name, got)
			}
			calls = append(calls, name)
			return false, err
		}
	}
	r := NewReconciler(ReconcileConfig{Phases: []RunPhase{
		LastPhase(phase("last-a", lastErr)), phase("a", firstErr),
		LastPhase(phase("last-b", nil)), phase("b", nil),
	}})
	err := r.runPhases(context.Background(), reconcileNopReporter{}, map[CellKind]bool{}, pr)
	if !errors.Is(err, firstErr) || !errors.Is(err, lastErr) {
		t.Fatalf("phase errors were not both retained: %v", err)
	}
	if want := []string{"a", "b", "last-a", "last-b"}; !slices.Equal(calls, want) {
		t.Fatalf("phase order = %v, want %v", calls, want)
	}
}

func TestReconcilePhasesStopBeforeDeferredWork(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls []string
	phase := func(name string) RunPhase {
		return func(context.Context, tasks.Reporter, map[CellKind]bool) (bool, error) {
			calls = append(calls, name)
			return false, nil
		}
	}
	r := NewReconciler(ReconcileConfig{Phases: []RunPhase{
		LastPhase(phase("deferred")),
		func(context.Context, tasks.Reporter, map[CellKind]bool) (bool, error) {
			calls = append(calls, "stop")
			cancel()
			return false, nil
		},
		phase("later"),
	}})
	if err := r.runPhases(ctx, reconcileNopReporter{}, map[CellKind]bool{}, &phaseRun{}); err != nil {
		t.Fatalf("unexpected phase error: %v", err)
	}
	if !slices.Equal(calls, []string{"stop"}) {
		t.Fatalf("phases ran after cancellation: %v", calls)
	}
}

func TestReconcileLastPhaseRunsDirectlyOutsideRun(t *testing.T) {
	called := false
	wantErr := errors.New("direct phase failed")
	ph := LastPhase(func(ctx context.Context, _ tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
		if pr := phaseRunOf(ctx); pr != nil || !pr.maintenance() || pr.forced() {
			t.Fatalf("unexpected phase defaults outside a run: %+v", pr)
		}
		called = true
		wrote[KindRoutingTile] = true
		return true, wantErr
	})
	wrote := map[CellKind]bool{}
	changed, err := ph(context.Background(), reconcileNopReporter{}, wrote)
	if !called || !changed || !wrote[KindRoutingTile] || !errors.Is(err, wantErr) {
		t.Fatalf("direct phase result: called=%v changed=%v wrote=%v err=%v", called, changed, wrote, err)
	}
}
