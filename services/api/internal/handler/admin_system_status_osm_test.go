package handler

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/systemstatus"
)

func TestOSMSnapshotFromAreas(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas`); err != nil {
		t.Fatalf("clear areas: %v", err)
	}

	empty, err := osmSnapshotFromAreas(ctx, tx)
	if err != nil || empty != (systemstatus.OSMSnapshot{}) {
		t.Fatalf("no areas: %+v %v", empty, err)
	}

	var jobID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status) VALUES ('status-test', 'status_test', 'running')
		RETURNING id::text`).Scan(&jobID); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	var doneJobID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status) VALUES ('status-test', 'status_test', 'completed')
		RETURNING id::text`).Scan(&doneJobID); err != nil {
		t.Fatalf("insert finished job: %v", err)
	}
	area := func(id string, edit func(*geodata.Area)) geodata.Area {
		a := segmentTestArea(id, id, id)
		a.OSMGeneration = 1
		if edit != nil {
			edit(&a)
		}
		return a
	}
	for _, a := range []geodata.Area{
		area("st-ok", nil),
		area("st-new", func(a *geodata.Area) { a.OSMGeneration = 0 }),
		area("st-working", func(a *geodata.Area) {
			a.WorkingJobID = &jobID
			a.LastError = &geodata.ErrorInfo{Code: "step_failed"} // the running job counts first
		}),
		// A working job that has ended no longer counts as importing.
		area("st-stale-job", func(a *geodata.Area) { a.WorkingJobID = &doneJobID }),
		area("st-failed", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: "step_failed"} }),
		area("st-too-old", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: geodata.CodeSourceTooOld} }),
		area("st-attention", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: geodata.CodeInterrupted} }),
		area("st-deleting", func(a *geodata.Area) {
			a.RequestedOps = []geodata.Op{geodata.OpDelete}
			a.LastError = &geodata.ErrorInfo{Code: "step_failed"}
		}),
		area("st-elevation-only", func(a *geodata.Area) {
			a.Features = []geodata.Feature{geodata.FeatureElevation}
			a.OSMGeneration = 0
		}),
	} {
		if err := geodata.InsertAreaRow(ctx, tx, a); err != nil {
			t.Fatalf("insert %s: %v", a.ID, err)
		}
	}

	got, err := osmSnapshotFromAreas(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	want := systemstatus.OSMSnapshot{
		RegionCount: 7, ImportedCount: 6, ImportingCount: 1, FailedCount: 1, NeedsRedownloadCount: 1,
	}
	if got != want {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
}
