package handler

import (
	"context"
	"math"
	"slices"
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

type spyStructuredParentReporter struct {
	totals           []int64
	progresses       []int64
	messageCodeCalls int
}

func (s *spyStructuredParentReporter) SetPhase(string)     {}
func (s *spyStructuredParentReporter) SetTotal(t int64)    { s.totals = append(s.totals, t) }
func (s *spyStructuredParentReporter) SetProgress(c int64) { s.progresses = append(s.progresses, c) }
func (s *spyStructuredParentReporter) Fail(string)         {}
func (s *spyStructuredParentReporter) Complete()           {}
func (s *spyStructuredParentReporter) SetMessageCode(string, map[string]any) {
	s.messageCodeCalls++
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

func TestRegionReporter_IsolatesSetMessageCodeFromParent(t *testing.T) {
	parent := &spyStructuredParentReporter{}
	reg := &regionReporter{inner: parent}

	reg.SetMessageCode("osm.import.merge_failed", map[string]any{"region_id": "reg_a"})
	reg.Fail("merge failed")

	if parent.messageCodeCalls != 0 {
		t.Fatalf("parent.SetMessageCode called %d times, want 0 (must not leak failed metadata)", parent.messageCodeCalls)
	}
	if reg.lastCode != "osm.import.merge_failed" {
		t.Fatalf("reg.lastCode = %q, want osm.import.merge_failed", reg.lastCode)
	}
	if !reg.failed || reg.lastErr != "merge failed" {
		t.Fatalf("reg failed=%v lastErr=%q", reg.failed, reg.lastErr)
	}
}

func TestDEMProgressTracker_CachedTilesNeverExceedTotal(t *testing.T) {
	parent := &spyStructuredParentReporter{}
	tracker := newDEMProgressTracker(parent, 50)

	// Simulate 4 concurrent workers where only 5 of 50 cells are missing.
	// Deliver callbacks out of order to verify monotonic clamping and single SetTotal.
	tracker.Update(2, 5)
	tracker.Update(1, 5) // out-of-order regression must be ignored
	tracker.Update(4, 5)
	tracker.Update(5, 5)
	tracker.Finish()

	if !slices.Equal(parent.totals, []int64{50, 5}) {
		t.Fatalf("totals = %v, want [50 5] (initial cells then len(missing) once)", parent.totals)
	}
	if !slices.Equal(parent.progresses, []int64{0, 2, 4, 5}) {
		t.Fatalf("progresses = %v, want [0 2 4 5] (strictly monotonic, never > 5)", parent.progresses)
	}
}

func TestDEMProgressTracker_AllCachedSetsFinalProgressToInitialTotal(t *testing.T) {
	parent := &spyStructuredParentReporter{}
	tracker := newDEMProgressTracker(parent, 12)
	tracker.Finish()

	if !slices.Equal(parent.totals, []int64{12}) {
		t.Fatalf("totals = %v, want [12]", parent.totals)
	}
	if !slices.Equal(parent.progresses, []int64{0, 12}) {
		t.Fatalf("progresses = %v, want [0 12]", parent.progresses)
	}
}

func TestTileBuildProgressCallback_MonotonicAndDeduplicated(t *testing.T) {
	fake := &fakeJobReporterDB{}
	cb := newTileBuildProgressCallback(fake, "tiles-job-1")

	cb(0, "discovering", 5)

	// Simulate concurrent workers reporting multiple progress updates and duplicate pct=100 for the same tile.
	var wg sync.WaitGroup
	for tileID := uint32(1); tileID <= 5; tileID++ {
		id := tileID
		wg.Go(func() {
			cb(id, "extracting", 50)
			cb(id, "writing", 100)
			cb(id, "done", 100) // duplicate 100% for same tile must not double-count
		})
	}
	wg.Wait()

	cb(math.MaxUint32, "landmarks: computing", 0)

	if !slices.Equal(fake.totals, []int64{5}) {
		t.Fatalf("totals = %v, want [5]", fake.totals)
	}
	// Progress must start with reset to 0 on discovering, followed by strictly monotonic 1..5.
	wantProgresses := []int64{0, 1, 2, 3, 4, 5}
	if !slices.Equal(fake.progresses, wantProgresses) {
		t.Fatalf("progresses = %v, want %v (strictly monotonic)", fake.progresses, wantProgresses)
	}
	if !slices.Equal(fake.phases, []string{"landmarks: computing"}) {
		t.Fatalf("phases = %v, want [landmarks: computing]", fake.phases)
	}
}
