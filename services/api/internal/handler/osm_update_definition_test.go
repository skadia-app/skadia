package handler

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestOSMUpdateTaskDefinitionRegisters(t *testing.T) {
	h := &Handler{}
	def := h.OSMUpdateTaskDefinition(nil)
	// Register validates the definition and panics on an invalid one.
	tasks.NewCatalog().Register(def)
	if def.Key != "geodata.osm_update" || def.Builtin == nil || def.Builtin.Key != def.Key {
		t.Fatalf("definition key %q builtin %+v", def.Key, def.Builtin)
	}
	if def.Resource != tasks.ResourceGeodata || !def.DiskGuard || def.RetryInterrupted {
		t.Fatalf("definition resource %q disk guard %v retry interrupted %v", def.Resource, def.DiskGuard, def.RetryInterrupted)
	}
}

// Only the engine ends a run row: the update work driven through the
// definition leaves its running row alone, also when a region fails.
func TestOSMUpdateRunLeavesRunRowRunning(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	ctx := context.Background()

	var foreign int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM osm_import_regions WHERE `+osmUpdatePatchableWhere).Scan(&foreign); err != nil {
		t.Fatalf("count patchable regions: %v", err)
	}
	if foreign != 0 {
		t.Fatalf("precondition: %d patchable regions already in the test database", foreign)
	}

	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour)
	ok := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-run-ok-"+suffix, []string{"summit"}, past)
	bad := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-run-bad-"+suffix, []string{"summit"}, past)
	backend := &fakeUpdateBackend{imported: map[string][]string{}, onImport: func(_ context.Context, id string) bool { return id != bad.RegionID }}
	useFakeUpdateBackend(t, backend)

	owner := "osm-run-" + suffix
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, owner)
	})
	var jobID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, triggered_by)
		VALUES ($1, 'geodata.osm_update', 'running', 'geodata.osm_update', 'manual')
		RETURNING id`, owner).Scan(&jobID); err != nil {
		t.Fatalf("insert run row: %v", err)
	}

	def := h.OSMUpdateTaskDefinition(nil)
	err := def.Run(ctx, tasks.RunContext{
		JobID:       jobID,
		UserID:      owner,
		Reporter:    &nopUpdateReporter{},
		TriggeredBy: tasks.TriggerManual,
	})
	if err == nil {
		t.Fatal("run with a failing region returned nil")
	}
	if len(backend.imported) != 2 {
		t.Fatalf("imported = %v, want both regions (%s, %s)", backend.imported, ok.RegionID, bad.RegionID)
	}

	var status string
	var finished *time.Time
	var errText *string
	if err := pool.QueryRow(ctx, `SELECT status, finished_at, error FROM background_jobs WHERE id = $1`, jobID).
		Scan(&status, &finished, &errText); err != nil {
		t.Fatalf("read run row: %v", err)
	}
	if status != "running" || finished != nil || errText != nil {
		t.Fatalf("run row = (%s, %v, %v), want running and untouched", status, finished, errText)
	}
}
