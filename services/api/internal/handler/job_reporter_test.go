package handler

import (
	"context"
	"sync"
	"testing"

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

func (f *fakeJobReporterDB) CompleteBackgroundJob(_ context.Context, _ string, failed bool, errorText string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = true
	f.failed = failed
	f.errorText = errorText
	f.completeCnt++
	return nil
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
