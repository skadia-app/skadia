package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// cancelledWith returns a context already cancelled with cause.
func cancelledWith(cause error) context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	return ctx
}

func TestIsResumableJob(t *testing.T) {
	now := time.Now()
	full := &Handler{Config: &HandlerConfig{DeploymentProfile: "full"}, BestEfforts: &bestefforts.Service{}}
	core := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}, BestEfforts: &bestefforts.Service{}}
	noBE := &Handler{Config: &HandlerConfig{DeploymentProfile: "full"}}

	for _, tc := range []struct {
		name string
		h    *Handler
		job  tasks.LegacyJob
		want bool
	}{
		{"segment recompute", full, tasks.LegacyJob{JobType: "segment_recompute", StartedAt: now}, true},
		{"segment publish", full, tasks.LegacyJob{JobType: "segment_publish", StartedAt: now}, false},
		{"best efforts", full, tasks.LegacyJob{JobType: "recalc_best_efforts", StartedAt: now}, true},
		{"best efforts all", full, tasks.LegacyJob{JobType: "recalc_best_efforts_all", StartedAt: now}, true},
		{"not resumable type", full, tasks.LegacyJob{JobType: "osm_import", StartedAt: now}, false},
		{"too old", full, tasks.LegacyJob{JobType: "segment_recompute", StartedAt: now.Add(-maxResumableJobAge - time.Minute)}, false},
		{"segment recompute in core", core, tasks.LegacyJob{JobType: "segment_recompute", StartedAt: now}, true},
		{"best efforts in core", core, tasks.LegacyJob{JobType: "recalc_best_efforts", StartedAt: now}, true},
		{"best efforts without service", noBE, tasks.LegacyJob{JobType: "recalc_best_efforts", StartedAt: now}, false},
	} {
		if got := tc.h.IsResumableJob(tc.job); got != tc.want {
			t.Errorf("%s: IsResumableJob = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLegacyJobStopCode(t *testing.T) {
	if got := legacyJobStopCode(context.Background()); got != "" {
		t.Fatalf("active context: %q, want empty", got)
	}
	for cause, want := range map[error]string{
		tasks.ErrCauseShutdown:      tasks.CodeShutdown,
		tasks.ErrCauseOwnershipLost: tasks.CodeInterrupted,
		tasks.ErrCauseCancelled:     tasks.CodeCancelled,
		context.Canceled:            tasks.CodeCancelled,
	} {
		if got := legacyJobStopCode(cancelledWith(cause)); got != want {
			t.Errorf("cause %v: %q, want %q", cause, got, want)
		}
	}
	if !keepRowForHandOver(cancelledWith(tasks.ErrCauseShutdown)) ||
		!keepRowForHandOver(cancelledWith(tasks.ErrCauseOwnershipLost)) {
		t.Fatal("shutdown and lost ownership must keep the row")
	}
	if keepRowForHandOver(cancelledWith(tasks.ErrCauseCancelled)) || keepRowForHandOver(context.Background()) {
		t.Fatal("a cancel request or an active context must not keep the row")
	}
}

// ctxBestEffortsService records calls and fails with the context error.
type ctxBestEffortsService struct{ calls []string }

func (s *ctxBestEffortsService) RecalcAll(ctx context.Context, userID string, fn bestefforts.RecalcProgressFunc) error {
	return s.RecalcAllFromCheckpoint(ctx, userID, "", fn)
}

func (s *ctxBestEffortsService) RecalcAllFromCheckpoint(ctx context.Context, userID, _ string, _ bestefforts.RecalcProgressFunc) error {
	s.calls = append(s.calls, userID)
	return ctx.Err()
}

func TestRunAllUsersBestEffortsRecalcLeavesRowOnShutdown(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"user-a", "user-b"}}
	runAllUsersBestEffortsRecalcFromCheckpoint(cancelledWith(tasks.ErrCauseShutdown), db, &ctxBestEffortsService{}, "job-1", allUsersBestEffortsCheckpoint{})
	if db.completed {
		t.Fatalf("job completed on shutdown (failed=%v, err=%q); the row must stay running", db.completedFail, db.completedErr)
	}
}

func TestRunAllUsersBestEffortsRecalcCancelledEndsCancelled(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"user-a", "user-b"}}
	runAllUsersBestEffortsRecalcFromCheckpoint(cancelledWith(tasks.ErrCauseCancelled), db, &ctxBestEffortsService{}, "job-1", allUsersBestEffortsCheckpoint{})
	if !db.completed || !db.completedFail || db.completedErr != tasks.CodeCancelled {
		t.Fatalf("completed=%v failed=%v err=%q, want failed 'cancelled'", db.completed, db.completedFail, db.completedErr)
	}
}

// --- database-backed tests ---

type resumeTestEnv struct {
	pool   *pgxpool.Pool
	db     *database.DB
	h      *Handler
	userID string
}

func newResumeTestEnv(t *testing.T) *resumeTestEnv {
	t.Helper()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, userID)
	})
	h := &Handler{DB: db, Config: &HandlerConfig{DeploymentProfile: "full"}}
	return &resumeTestEnv{pool: pool, db: db, h: h, userID: userID}
}

// insertRunningJob inserts a running job row (entity_id = a fresh segment id).
func (env *resumeTestEnv) insertRunningJob(t *testing.T, jobType string) (jobID, segmentID string) {
	t.Helper()
	segmentID = uuid.NewString()
	name := "test segment"
	jobID, err := env.db.InsertBackgroundJob(context.Background(), env.userID, jobType, &segmentID, &name, 1)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}
	return jobID, segmentID
}

// insertCountsRefreshJob inserts the running row of a refresh of segment counts.
func (env *resumeTestEnv) insertCountsRefreshJob(t *testing.T) (jobID, segmentID string) {
	t.Helper()
	segmentID = uuid.NewString()
	jobID, err := env.h.insertSegmentCountsJob(context.Background(), env.userID, segmentID, "test segment")
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}
	return jobID, segmentID
}

func (env *resumeTestEnv) jobState(t *testing.T, jobID string) (status, errText string, worker *string, cancellable bool) {
	t.Helper()
	var e *string
	if err := env.pool.QueryRow(context.Background(),
		`SELECT status, error, worker_id, cancellable FROM background_jobs WHERE id = $1`, jobID).
		Scan(&status, &e, &worker, &cancellable); err != nil {
		t.Fatalf("read job: %v", err)
	}
	if e != nil {
		errText = *e
	}
	return
}

// startResumeEngine installs a scheduler engine with the handler's resume
// hooks as the default.
func startResumeEngine(t *testing.T, env *resumeTestEnv) *tasks.Engine {
	t.Helper()
	return startTestEngine(t, env.pool, tasks.NewCatalog(), tasks.Hooks{
		Resumable: env.h.IsResumableJob, CanResume: env.h.CanResumeJob, Resume: env.h.ResumeJob,
	})
}

// startTestEngine installs a scheduler engine as the default, registered as
// a worker but without its loops (tests drive it directly).
func startTestEngine(t *testing.T, pool *pgxpool.Pool, cat *tasks.Catalog, hooks tasks.Hooks) *tasks.Engine {
	t.Helper()
	return startTestEngineAs(t, pool, newTestWorkerID(), cat, hooks)
}

func newTestWorkerID() string {
	return "test-handler-" + uuid.NewString()[:8]
}

// startTestEngineAs is startTestEngine with a given worker ID, for a pool
// whose sessions carry it.
func startTestEngineAs(t *testing.T, pool *pgxpool.Pool, workerID string, cat *tasks.Catalog, hooks tasks.Hooks) *tasks.Engine {
	t.Helper()
	mgr := shutdown.NewManager()
	e, err := tasks.New(pool, tasks.Config{
		WorkerID:    workerID,
		Hostname:    "test-host",
		RunsTasks:   true,
		Volumes:     tasks.AllVolumes,
		DatabaseURL: testdb.RequireSafeDSN(t),
		Catalog:     cat,
		Spawner:     mgr,
		Metrics:     observability.NewTaskMetrics(prometheus.NewRegistry()),
		Timing: tasks.EngineTiming{Reaper: time.Hour, Heartbeat: time.Hour, Claim: time.Hour, StatementTO: 10 * time.Second,
			ReapSettle: -1}, // tests reap right after the registration
	}, hooks)
	if err != nil {
		t.Fatalf("tasks.New: %v", err)
	}
	if err := e.RegisterWorker(context.Background()); err != nil {
		t.Fatalf("RegisterWorker: %v", err)
	}
	prev := tasks.Default()
	tasks.SetDefault(e)
	t.Cleanup(func() {
		e.BeginShutdown(context.Background())
		drained := mgr.Shutdown(5 * time.Second)
		e.FinishShutdown(context.Background(), drained)
		tasks.SetDefault(prev)
		_, _ = pool.Exec(dbaccount.System(context.Background(), dbaccount.Jobs), `DELETE FROM task_workers WHERE worker_id = $1`, workerID)
	})
	return e
}

// Regression: a refresh of segment counts interrupted by a restart (row left
// running, its worker gone) is resumed by the scheduler instead of failed.
func TestInterruptedSegmentCountsRefreshIsResumed(t *testing.T) {
	env := newResumeTestEnv(t)
	e := startResumeEngine(t, env)
	jobID, _ := env.insertCountsRefreshJob(t)
	// The process that ran it is gone without a worker row.
	if _, err := env.pool.Exec(context.Background(),
		`UPDATE background_jobs SET worker_id = $2 WHERE id = $1`, jobID, "test-dead-"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("mark orphan: %v", err)
	}

	e.ReapOnce(context.Background())

	deadline := time.Now().Add(15 * time.Second)
	for {
		status, errText, worker, cancellable := env.jobState(t, jobID)
		if status == "completed" {
			if worker == nil || *worker != e.WorkerID() {
				t.Fatalf("worker_id = %v, want the resuming worker %s", worker, e.WorkerID())
			}
			if !cancellable {
				t.Fatal("resumed job is not marked cancellable")
			}
			return
		}
		if status != "running" {
			t.Fatalf("status = %s (error %q), want resumed and completed", status, errText)
		}
		if time.Now().After(deadline) {
			t.Fatalf("job still running after takeover")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Nothing creates jobs that publish a segment or match all activities on it
// again any more. A row left by an older version ends as interrupted and
// changes no efforts.
func TestInterruptedOldSegmentJobsEndAsInterrupted(t *testing.T) {
	lifts := newImportedLiftEnv(t)
	env := &resumeTestEnv{pool: lifts.h.DB.Pool, db: lifts.h.DB, h: lifts.h, userID: lifts.userID}
	e := startResumeEngine(t, env)
	name := "test segment"
	for _, jobType := range []string{"segment_publish", "segment_recompute"} {
		jobID, err := env.db.InsertBackgroundJob(t.Context(), env.userID, jobType, &lifts.drawn, &name, 1)
		if err != nil {
			t.Fatalf("insert job: %v", err)
		}
		if _, err := env.pool.Exec(t.Context(),
			`UPDATE background_jobs SET worker_id = $2 WHERE id = $1`, jobID, "test-dead-"+uuid.NewString()[:8]); err != nil {
			t.Fatalf("mark orphan: %v", err)
		}
		e.ReapOnce(t.Context())
		if status, errText, _, _ := env.jobState(t, jobID); status != "failed" || errText != tasks.CodeInterrupted {
			t.Errorf("%s: status %s error %q, want failed as interrupted", jobType, status, errText)
		}
	}
	if id, _ := lifts.current(t, lifts.drawn); id != lifts.drawnEffort {
		t.Errorf("effort %s, want the untouched %s", id, lifts.drawnEffort)
	}
}

// A resume function stopped by an orderly shutdown leaves its row running
// for the next worker.
func TestResumedJobStoppedByShutdownStaysRunning(t *testing.T) {
	env := newResumeTestEnv(t)
	e := startResumeEngine(t, env)
	jobID, _ := env.insertCountsRefreshJob(t)
	// Once closing, GoJob starts the function with the shutdown cause.
	e.BeginShutdown(context.Background())

	env.h.ResumeJob(tasks.LegacyJob{ID: jobID, UserID: env.userID, JobType: "segment_recompute", StartedAt: time.Now()})

	deadline := time.Now().Add(5 * time.Second)
	for e.LocalJobCount() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.LocalJobCount(); n != 0 {
		t.Fatalf("resume function still running (%d local jobs)", n)
	}
	if status, errText, _, _ := env.jobState(t, jobID); status != "running" {
		t.Fatalf("status = %s (error %q), want running", status, errText)
	}
}

func TestFinishResumedJobByCause(t *testing.T) {
	env := newResumeTestEnv(t)
	for _, tc := range []struct {
		cause      error
		wantStatus string
		wantErr    string
	}{
		{tasks.ErrCauseShutdown, "running", ""},
		{tasks.ErrCauseOwnershipLost, "running", ""},
		{tasks.ErrCauseCancelled, "failed", tasks.CodeCancelled},
	} {
		jobID, _ := env.insertRunningJob(t, "recalc_best_efforts_all_"+tc.cause.Error())
		env.h.finishResumedJob(cancelledWith(tc.cause), jobID, errors.New("context canceled"))
		status, errText, _, _ := env.jobState(t, jobID)
		if status != tc.wantStatus || errText != tc.wantErr {
			t.Errorf("cause %v: status %s error %q, want %s %q", tc.cause, status, errText, tc.wantStatus, tc.wantErr)
		}
	}
}

func TestSegmentToPrivateRecomputeKeepsRowOnShutdown(t *testing.T) {
	env := newResumeTestEnv(t)
	jobID, segmentID := env.insertCountsRefreshJob(t)
	env.h.runSegmentToPrivateRecompute(cancelledWith(tasks.ErrCauseShutdown), jobID, segmentID)
	if status, errText, _, _ := env.jobState(t, jobID); status != "running" {
		t.Fatalf("status = %s (error %q), want running", status, errText)
	}
	env.h.runSegmentToPrivateRecompute(cancelledWith(tasks.ErrCauseCancelled), jobID, segmentID)
	if status, errText, _, _ := env.jobState(t, jobID); status != "failed" || errText != tasks.CodeCancelled {
		t.Fatalf("status = %s error %q, want failed cancelled", status, errText)
	}
}

// A refresh of segment counts (public→private switch) taken over by another
// worker is resumed as such, not as a re-match of all activities, which would
// reset the row's progress to the number of activities.
func TestTakenOverSegmentCountsRefreshResumesAsSuch(t *testing.T) {
	env := newResumeTestEnv(t)
	e := startResumeEngine(t, env)
	jobID, _ := env.insertCountsRefreshJob(t)
	if _, err := env.pool.Exec(context.Background(),
		`UPDATE background_jobs SET worker_id = $2 WHERE id = $1`, jobID, "test-dead-"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("mark orphan: %v", err)
	}

	e.ReapOnce(context.Background())

	deadline := time.Now().Add(15 * time.Second)
	for {
		status, errText, _, _ := env.jobState(t, jobID)
		if status == "completed" {
			break
		}
		if status != "running" {
			t.Fatalf("status = %s (error %q), want resumed and completed", status, errText)
		}
		if time.Now().After(deadline) {
			t.Fatal("job still running after takeover")
		}
		time.Sleep(50 * time.Millisecond)
	}
	var total int64
	if err := env.pool.QueryRow(context.Background(), `SELECT progress_total FROM background_jobs WHERE id = $1`, jobID).Scan(&total); err != nil {
		t.Fatalf("read progress: %v", err)
	}
	if total != 1 {
		t.Fatalf("progress_total = %d, want 1 (a re-match of all activities resets it)", total)
	}
}

func TestSegmentRecomputeKind(t *testing.T) {
	for raw, want := range map[string]string{
		``:         "",
		`{}`:       "",
		`not json`: "",
		`{"segment_recompute_kind":"effort_ranks"}`: segmentRecomputeEffortRanks,
	} {
		if got := segmentRecomputeKind([]byte(raw)); got != want {
			t.Errorf("segmentRecomputeKind(%q) = %q, want %q", raw, got, want)
		}
	}
}

// A transient error while loading a taken-over job leaves its row running
// on the worker that took it over, marked cancellable for the scheduler's
// own-orphan path, which resumes it again later.
func TestTakenOverJobSurvivesLoadError(t *testing.T) {
	env := newResumeTestEnv(t)
	e := startResumeEngine(t, env)
	jobID, _ := env.insertCountsRefreshJob(t)
	if _, err := env.pool.Exec(context.Background(),
		`UPDATE background_jobs SET worker_id = $2 WHERE id = $1`, jobID, "test-dead-"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("mark orphan: %v", err)
	}
	prev := resumeLoadTimeout
	resumeLoadTimeout = time.Nanosecond // the load times out
	t.Cleanup(func() { resumeLoadTimeout = prev })

	e.ReapOnce(context.Background())

	status, errText, worker, cancellable := env.jobState(t, jobID)
	if status != "running" || worker == nil || *worker != e.WorkerID() || !cancellable {
		t.Fatalf("after a load error: status %s (error %q) worker %v cancellable %v, want running on %s and cancellable",
			status, errText, worker, cancellable, e.WorkerID())
	}

	// The scheduler resumes it again; this time the load succeeds.
	resumeLoadTimeout = prev
	env.h.ResumeJob(tasks.LegacyJob{ID: jobID, UserID: env.userID, JobType: "segment_recompute", StartedAt: time.Now()})
	deadline := time.Now().Add(15 * time.Second)
	for {
		status, errText, _, _ := env.jobState(t, jobID)
		if status == "completed" {
			return
		}
		if status != "running" {
			t.Fatalf("status = %s (error %q), want resumed and completed", status, errText)
		}
		if time.Now().After(deadline) {
			t.Fatal("job still running after the second resume")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
