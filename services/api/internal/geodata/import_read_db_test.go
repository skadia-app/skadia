package geodata

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestImportReadAcrossWorkers(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	e.useRealSteps(StepOSMImport)
	const id = "read-a"
	h.addArea(id, FeatureOSMData)
	h.addArea("read-b", FeatureOSMData)

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	e.pipe.importFn = func(ctx context.Context, reg osm.Region, cfg osm.PipelineConfig) error {
		if cfg.MemoryInterrupted || reg.ID != id {
			t.Fatalf("first read: %s, interrupted=%v", reg.ID, cfg.MemoryInterrupted)
		}
		if err := cfg.RecordRead(osm.ImportRead{Reason: osm.ReadMemory}, true); err != nil {
			t.Fatal(err)
		}
		a := h.area(id)
		current, last, blocked := a.ImportReads(true)
		if current == nil || current.Reason != osm.ReadMemory || last != nil || blocked || !a.Import.ReadingMemory {
			t.Fatalf("before process launch: %+v", a.Import)
		}
		cancel(tasks.ErrCauseOwnershipLost)
		return ctx.Err()
	}
	if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tasks.ErrCauseOwnershipLost) {
		t.Fatalf("lost worker: %v", err)
	}
	h.exec("UPDATE background_jobs SET status='failed', error='interrupted' WHERE id=$1", h.jobID)
	h.jobID = h.newJob(ReconcileKey, "running", "", time.Time{})
	ctx = t.Context()
	e.pipe.importFn = func(_ context.Context, reg osm.Region, cfg osm.PipelineConfig) error {
		if cfg.MemoryInterrupted != (reg.ID == id) {
			t.Fatalf("area %s: interrupted=%v", reg.ID, cfg.MemoryInterrupted)
		}
		if reg.ID == id {
			if err := cfg.RecordRead(osm.ImportRead{Reason: osm.ReadInterrupted}, false); err != nil {
				t.Fatal(err)
			}
			return errors.New("database unavailable")
		}
		return cfg.RecordRead(osm.ImportRead{Reason: osm.ReadMemory}, false)
	}
	if err := h.run(ctx, tasks.TriggerSchedule); err != nil {
		t.Fatal(err)
	}
	a := h.area(id)
	current, last, blocked := a.ImportReads(false)
	if a.LastError == nil || a.LastError.Code != CodeInterrupted || !blocked || current != nil || last == nil || last.Reason != osm.ReadMemory || len(h.stepsOf(id)) != 0 {
		t.Fatalf("interrupted: %+v, error=%v", a.Import, a.LastError)
	}
	if _, last, blocked := h.area("read-b").ImportReads(false); blocked || last == nil || last.Reason != osm.ReadMemory {
		t.Fatalf("other area: %+v blocked=%v", last, blocked)
	}

	if _, err := Retry(ctx, h.tx, id, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(ctx, tasks.TriggerManual); err == nil {
		t.Fatal("database failure not reported")
	}
	if _, last, blocked := h.area(id).ImportReads(false); !blocked || last == nil || last.Reason != osm.ReadInterrupted {
		t.Fatalf("failed retry: %+v blocked=%v", last, blocked)
	}
	// A changed revision starts new work. It must not lift the restriction.
	if _, err := RequestReimport(ctx, h.tx, id, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	e.pipe.importFn = func(_ context.Context, _ osm.Region, cfg osm.PipelineConfig) error {
		if !cfg.MemoryInterrupted {
			t.Fatal("new revision lost the interruption")
		}
		return cfg.RecordRead(osm.ImportRead{Reason: osm.ReadInterrupted}, false)
	}
	if err := h.run(ctx, tasks.TriggerManual); err != nil {
		t.Fatal(err)
	}
	a = h.area(id)
	if current, last, blocked := a.ImportReads(false); blocked || current != nil || last == nil || last.Reason != osm.ReadInterrupted || a.Attempt.Begun() {
		t.Fatalf("successful retry: %+v, stats=%+v", a.Attempt, a.LastRunStats)
	}
	if _, err := RequestReimport(ctx, h.tx, id, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	e.pipe.importFn = func(_ context.Context, _ osm.Region, cfg osm.PipelineConfig) error {
		if cfg.MemoryInterrupted {
			t.Fatal("success did not restore budget selection")
		}
		return cfg.RecordRead(osm.ImportRead{Reason: osm.ReadMemory}, false)
	}
	if err := h.run(ctx, tasks.TriggerManual); err != nil {
		t.Fatal(err)
	}
	if _, last, _ := h.area(id).ImportReads(false); last == nil || last.Reason != osm.ReadMemory {
		t.Fatalf("next import: %+v", last)
	}
}

func TestImportReadOnlyLostMemoryReadChangesPath(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		step       StepID
		reason     string
		active     bool
	}{
		{"download", CodeInterrupted, StepSourceFetch, "", false},
		{"filter", CodeInterrupted, StepOSMImport, "", false},
		{"merge", CodeInterrupted, StepOSMImport, osm.ReadMemory, false},
		{"database", CodeInterrupted, StepOSMImport, osm.ReadBudget, false},
		{"fallback", CodeInterrupted, StepOSMImport, osm.ReadMemoryRetry, false},
		{"cancelled", CodeCancelled, StepOSMImport, osm.ReadMemory, true},
		{"disk", CodeDiskLow, StepOSMImport, osm.ReadMemory, true},
		{"timeout", CodeTimeout, StepOSMImport, osm.ReadMemory, true},
		{"heartbeat", CodeInterrupted, StepOSMImport, osm.ReadMemory, true},
		{"shutdown", tasks.CodeShutdown, StepOSMImport, osm.ReadMemory, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecHarness(t)
			ctx := t.Context()
			const id = "read-other"
			h.addArea(id, FeatureOSMData)
			r := h.reconciler()
			run, _, err := r.claimArea(ctx, h.jobID, id, true)
			if err != nil || run == nil {
				t.Fatalf("claim: %v", err)
			}
			run.step = &tc.step
			if tc.reason != "" {
				if err := r.readRecorder(ctx, run)(osm.ImportRead{Reason: tc.reason}, tc.active); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.saveAttempt(ctx, run); err != nil {
				t.Fatal(err)
			}
			h.exec("UPDATE background_jobs SET status='failed', error=$2 WHERE id=$1", h.jobID, tc.code)
			if tc.name == "heartbeat" {
				h.exec(`UPDATE background_jobs SET metadata = '{"ownership_lost":true}' WHERE id=$1`, h.jobID)
			}
			if n, err := ReleaseStaleAreas(ctx, h.tx); err != nil || n != 1 {
				t.Fatalf("release: %d %v", n, err)
			}
			a := h.area(id)
			if a.Import.Interrupted || a.Import.ReadingMemory {
				t.Fatalf("unexpected restriction: %+v", a.Import)
			}
			if err := r.readRecorder(ctx, run)(osm.ImportRead{Reason: osm.ReadMemory}, true); !errors.Is(err, errAreaLost) {
				t.Fatalf("late write: %v", err)
			}
		})
	}
}

// An older worker can release the job and replace attempt without knowing
// the read state. A subsequent worker still sees the recorded interruption.
func TestImportReadAcrossConnections(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	observer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Release()
	id, jobID := "read-"+uuid.NewString(), uuid.NewString()
	if _, err := CreateArea(ctx, pool, newTestArea(id, FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, "DELETE FROM geo_areas WHERE id=$1", id)
		_, _ = pool.Exec(bg, "DELETE FROM geo_sources WHERE id=$1", id)
		_, _ = pool.Exec(bg, "DELETE FROM background_jobs WHERE id=$1", jobID)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs (id,user_id,job_type,status) VALUES ($1,'system',$2,'running')`, jobID, id); err != nil {
		t.Fatal(err)
	}
	r := NewReconciler(ReconcileConfig{DB: pool})
	run, _, err := r.claimArea(ctx, jobID, id, true)
	if err != nil || run == nil {
		t.Fatalf("claim: %v", err)
	}
	if err := r.setWorkingStep(ctx, run, string(StepOSMImport)); err != nil {
		t.Fatal(err)
	}
	if err := r.readRecorder(ctx, run)(osm.ImportRead{Reason: osm.ReadMemory}, true); err != nil {
		t.Fatal(err)
	}
	a, err := GetArea(ctx, observer, id)
	if err != nil || !a.Import.ReadingMemory || a.Import.Interrupted {
		t.Fatalf("before launch: %+v, %v", a.Import, err)
	}
	if _, err := observer.Exec(ctx, `UPDATE background_jobs SET status='failed', error='interrupted' WHERE id=$1`, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := observer.Exec(ctx, `UPDATE geo_areas SET working_step=NULL,working_job_id=NULL,attempt='{}' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	a, err = GetArea(ctx, pool, id)
	if err != nil || !a.Import.Interrupted {
		t.Fatalf("legacy release: %+v, %v", a.Import, err)
	}
	if _, err := observer.Exec(ctx, `UPDATE geo_areas SET osm_generation=osm_generation+1 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	a, err = GetArea(ctx, pool, id)
	if err != nil || a.Import.Interrupted || a.Import.Latest != nil {
		t.Fatalf("legacy success: %+v, %v", a.Import, err)
	}
}

func TestImportContentVersionFollowsSuccessfulStep(t *testing.T) {
	h := newRecHarness(t)
	ctx := t.Context()
	const id = "read-content"
	h.addArea(id, FeatureOSMData)
	// A newer peer imported the area. A failed import must neither
	// downgrade its version nor turn it into an unversioned area.
	const previous = ImportContentVersion + 1
	h.exec(`UPDATE geo_areas SET osm_generation=1, requested_ops='{reimport}',
        last_run_stats=jsonb_build_object('osm_read',jsonb_build_object('generation',1,'content_version',$2::int))
        WHERE id=$1`, id, previous)
	h.override[StepOSMImport] = func(_ context.Context, in StepInput) (StepResult, error) {
		if err := in.RecordRead(osm.ImportRead{Reason: osm.ReadMemory}, true); err != nil {
			t.Fatal(err)
		}
		if err := in.RecordRead(osm.ImportRead{Reason: osm.ReadMemory}, false); err != nil {
			t.Fatal(err)
		}
		return StepResult{}, errors.New("import failed")
	}
	if err := h.run(ctx, tasks.TriggerManual); err == nil {
		t.Fatal("expected import failure")
	}
	if a := h.area(id); a.Import.ContentVersion != previous || a.OSMGeneration != 1 || a.Import.Latest == nil {
		t.Fatalf("failed import changed content: %+v", a.Import)
	}
	delete(h.override, StepOSMImport)
	h.override[StepOSMEnrich] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("later step failed")
	}
	if _, err := Retry(ctx, h.tx, id, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(ctx, tasks.TriggerManual); err == nil {
		t.Fatal("expected enrichment failure")
	}
	if a := h.area(id); a.OSMGeneration != 2 || a.Import.ContentVersion != ImportContentVersion {
		t.Fatalf("committed import: generation=%d, state=%+v", a.OSMGeneration, a.Import)
	}
}
