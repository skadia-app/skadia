package handler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

type fakeJobReporterDB struct {
	mu          sync.Mutex
	phases      []string
	totals      []int64
	progresses  []int64
	completed   bool
	failed      bool
	errorText   string
	completeCnt int

	// failCompletions is the number of completions that fail before one succeeds.
	failCompletions int
}

func (f *fakeJobReporterDB) UpdateBackgroundJobPhase(_ context.Context, _ string, phase string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.phases = append(f.phases, phase)
	return nil
}

func (f *fakeJobReporterDB) UpdateBackgroundJobTotal(_ context.Context, _ string, total int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.totals = append(f.totals, total)
	return nil
}

func (f *fakeJobReporterDB) UpdateBackgroundJobProgress(_ context.Context, _ string, current int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.progresses = append(f.progresses, current)
	return nil
}

func (f *fakeJobReporterDB) CompleteBackgroundJobWithOptions(_ context.Context, _ string, failed bool, errorText string, _ database.CompleteJobOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCompletions > 0 {
		f.failCompletions--
		return errors.New("connection lost")
	}
	f.completed = true
	f.failed = failed
	f.errorText = errorText
	f.completeCnt++
	return nil
}

// A final update that fails is tried again.
func TestJobReporterRetriesAFailedCompletion(t *testing.T) {
	fake := &fakeJobReporterDB{failCompletions: 1}
	r := &jobReporter{ops: fake, jobID: "job-1"}

	r.Complete()

	if !fake.completed || fake.failed || fake.completeCnt != 1 {
		t.Fatalf("completed=%v failed=%v count=%d, want the job completed once", fake.completed, fake.failed, fake.completeCnt)
	}
}

func TestJobReporterFail_PersistsErrorMessage(t *testing.T) {
	fake := &fakeJobReporterDB{}
	r := &jobReporter{ops: fake, jobID: "job-1"}

	r.Fail("Merge fehlgeschlagen: duplicate key")

	if !r.failed {
		t.Fatal("expected reporter.failed to be true")
	}
	if !fake.completed || !fake.failed {
		t.Fatalf("expected CompleteBackgroundJob(failed=true), got completed=%v failed=%v", fake.completed, fake.failed)
	}
	if fake.errorText != "Merge fehlgeschlagen: duplicate key" {
		t.Fatalf("errorText = %q, want %q", fake.errorText, "Merge fehlgeschlagen: duplicate key")
	}
	if fake.completeCnt != 1 {
		t.Fatalf("CompleteBackgroundJob calls = %d, want 1", fake.completeCnt)
	}
}

// A failure reported after the job's context ended is a consequence of the
// stop: the row ends with the stop code, which notifies nobody.
func TestJobReporterFail_StoppedJobEndsWithStopCode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		want  string
	}{
		{"shutdown", tasks.ErrCauseShutdown, tasks.CodeShutdown},
		{"admin cancel", tasks.ErrCauseCancelled, tasks.CodeCancelled},
		{"ownership lost", tasks.ErrCauseOwnershipLost, tasks.CodeInterrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			cancel(tc.cause)
			fake := &fakeJobReporterDB{}
			r := &jobReporter{ops: fake, jobID: "job-stop", stop: ctx}

			r.Fail("Spatial Enrichment fehlgeschlagen: context canceled")

			if !r.failed || !fake.failed || fake.errorText != tc.want {
				t.Fatalf("failed=%v row failed=%v errorText=%q, want stop code %q", r.failed, fake.failed, fake.errorText, tc.want)
			}
		})
	}

	fake := &fakeJobReporterDB{}
	r := &jobReporter{ops: fake, jobID: "job-live", stop: context.Background()}
	r.Fail("Spatial Enrichment fehlgeschlagen: boom")
	if fake.errorText != "Spatial Enrichment fehlgeschlagen: boom" {
		t.Fatalf("running job errorText = %q, want the pipeline message", fake.errorText)
	}
}

// failStoppedJob ends the row of a stopped job with the stop code, and does
// nothing when the job already reported its failure.
func TestFailStoppedJobEndsTheRowOnce(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(tasks.ErrCauseShutdown)

	fake := &fakeJobReporterDB{}
	failStoppedJob(ctx, &jobReporter{ops: fake, jobID: "job-silent", stop: ctx})
	if fake.completeCnt != 1 || !fake.failed || fake.errorText != tasks.CodeShutdown {
		t.Fatalf("completions=%d failed=%v errorText=%q, want one failure with the stop code", fake.completeCnt, fake.failed, fake.errorText)
	}

	fake = &fakeJobReporterDB{}
	r := &jobReporter{ops: fake, jobID: "job-reported", stop: ctx}
	r.Fail("context canceled")
	failStoppedJob(ctx, r)
	if fake.completeCnt != 1 || fake.errorText != tasks.CodeShutdown {
		t.Fatalf("completions=%d errorText=%q, want one failure with the stop code", fake.completeCnt, fake.errorText)
	}
}

func TestJobReporterCompleteWithError_PreservesPartialWarning(t *testing.T) {
	fake := &fakeJobReporterDB{}
	r := &jobReporter{ops: fake, jobID: "job-2"}

	r.CompleteWithError("1/2 Regionen importiert. Fehlgeschlagen: test-b")

	if fake.failed {
		t.Fatal("expected failed=false for partial warning completion")
	}
	if fake.errorText != "1/2 Regionen importiert. Fehlgeschlagen: test-b" {
		t.Fatalf("errorText = %q", fake.errorText)
	}
}

// A report waits for a free connection only for a limited time, so it does
// not hold the job up while the pool is full.
func TestJobReporterDoesNotWaitForAFullPool(t *testing.T) {
	setup := testdb.Open(t)
	var jobID string
	if err := setup.QueryRow(t.Context(), `INSERT INTO background_jobs (user_id, job_type, status, phase)
		VALUES ('synthetic-reporter', 'synthetic_report', 'running', 'before') RETURNING id::text`).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = setup.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
	})
	pool, sw := strict.Open(t)
	jobs := dbaccount.System(t.Context(), dbaccount.Jobs)
	var held []*pgxpool.Conn
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(jobs)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	reports := func(r *jobReporter) {
		r.SetPhase("after")
		r.SetTotal(7)
		r.SetProgress(3)
	}
	r := &jobReporter{db: &database.DB{Pool: pool, Accounts: sw}, jobID: jobID, limit: 20 * time.Millisecond}
	done := make(chan struct{})
	go func() { defer close(done); reports(r) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("the reports wait for a connection")
	}
	for _, conn := range held {
		conn.Release()
	}
	<-done

	var phase string
	var total, current int64
	read := func() {
		t.Helper()
		if err := setup.QueryRow(t.Context(), `SELECT phase, COALESCE(progress_total, 0), COALESCE(progress_current, 0)
			FROM background_jobs WHERE id = $1`, jobID).Scan(&phase, &total, &current); err != nil {
			t.Fatal(err)
		}
	}
	if read(); phase != "before" {
		t.Fatalf("phase %q was written without a connection", phase)
	}
	r.limit = 0
	reports(r)
	if read(); phase != "after" || total != 7 || current != 3 {
		t.Fatalf("job shows %q %d/%d, want after 3/7", phase, current, total)
	}
}
