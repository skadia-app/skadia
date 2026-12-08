package geodata

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestReconcile_RunStartRefreshesSourceURLs(t *testing.T) {
	h := newRecHarness(t)
	var calls int
	cfg := h.reconciler().cfg
	cfg.RefreshSourceURLs = func(_ context.Context, q Querier) (int, error) {
		if q == nil {
			t.Error("no querier")
		}
		calls++
		return 2, nil
	}
	if err := NewReconciler(cfg).Run(context.Background(), tasks.RunContext{JobID: h.jobID, UserID: tasks.SystemUserID,
		Reporter: h.rep, TriggeredBy: tasks.TriggerManual}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}
