package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// engineTestEnv isolates one test: every task key, job type and worker id
// starts with prefix, and cleanup removes exactly those rows.
type engineTestEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	dsn    string
	cat    *Catalog
	prefix string
	set    mapSettings
}

func newEngineTestEnv(t *testing.T) *engineTestEnv {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	pool := testdb.Open(t)
	env := &engineTestEnv{t: t, pool: pool, dsn: dsn, cat: NewCatalog(),
		prefix: "test" + strings.ReplaceAll(uuid.NewString()[:8], "-", ""), set: mapSettings{}}
	t.Cleanup(func() {
		ctx := context.Background()
		like := env.prefix + "%"
		_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE task_key LIKE $1 OR job_type LIKE $1`, like)
		_, _ = pool.Exec(ctx, `DELETE FROM task_schedules WHERE task_key LIKE $1`, like)
		_, _ = pool.Exec(ctx, `DELETE FROM task_workers WHERE worker_id LIKE $1`, like)
	})
	return env
}

func (env *engineTestEnv) key(name string) string { return env.prefix + "." + name }

// register adds a cluster task with defaults suitable for tests.
func (env *engineTestEnv) register(name string, run func(ctx context.Context, rc RunContext) error, mut ...func(*Definition)) *Definition {
	d := Definition{Key: env.key(name), Run: run, MaxRuntime: time.Minute}
	for _, m := range mut {
		m(&d)
	}
	env.cat.Register(d)
	def, _ := env.cat.Lookup(d.Key)
	return def
}

type testEngine struct {
	*Engine
	mgr *shutdown.Manager
}

func (env *engineTestEnv) engine(name string, mut ...func(*Config)) *testEngine {
	env.t.Helper()
	mgr := shutdown.NewManager()
	cfg := Config{
		WorkerID:              env.prefix + "-" + name,
		Hostname:              "test-host",
		RunsTasks:             true,
		Volumes:               AllVolumes,
		DatabaseURL:           env.dsn,
		Catalog:               env.cat,
		Settings:              env.set,
		LegacyGeodataJobTypes: []string{env.key("legacy_geodata")},
		Spawner:               mgr,
		Metrics:               observability.NewTaskMetrics(prometheus.NewRegistry()),
		Timing: EngineTiming{
			Heartbeat: 50 * time.Millisecond, Claim: 50 * time.Millisecond, ClaimJitter: -1,
			Reaper: time.Hour, DiskGuard: 50 * time.Millisecond, StartJitter: -1,
			StatementTO: 10 * time.Second, ProgressEvery: time.Millisecond,
			ReapSettle: -1, // reaper_settle_db_test.go covers the wait
		},
	}
	cfg.manualHeartbeat = true // tests drive heartbeatOnce; mut may switch the loops on
	for _, m := range mut {
		m(&cfg)
	}
	e, err := New(env.pool, cfg, Hooks{})
	if err != nil {
		env.t.Fatal(err)
	}
	e.skipRegionReset = true
	if err := e.RegisterWorker(context.Background()); err != nil {
		env.t.Fatal(err)
	}
	te := &testEngine{Engine: e, mgr: mgr}
	env.t.Cleanup(func() {
		e.BeginShutdown(context.Background())
		drained := mgr.Shutdown(5 * time.Second)
		e.FinishShutdown(context.Background(), drained)
	})
	return te
}

// insertSchedule adds a due (or not) system schedule for key.
func (env *engineTestEnv) insertSchedule(key string, timing Timing, next *time.Time, extra ...string) string {
	env.t.Helper()
	if timing.Kind == "" {
		timing = Timing{Kind: KindInterval, IntervalSeconds: 3600}
	}
	timing = timing.Normalize("UTC", time.Now())
	var builtin any
	if len(extra) > 0 {
		builtin = extra[0]
	}
	args := append([]any{key, next, builtin}, timingArgs(timing)...)
	var id string
	if err := env.pool.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, next_run_at, builtin_key, `+timingColumns+`)
		VALUES ($1, 'system', $2, $3, `+timingValuesClause(4)+`) RETURNING id::text`, args...).Scan(&id); err != nil {
		env.t.Fatalf("insert schedule: %v", err)
	}
	return id
}

func dueNow() *time.Time { t := time.Now().Add(-time.Second); return &t }

func (env *engineTestEnv) schedule(id string) scheduleRow {
	env.t.Helper()
	var running *string
	s, err := scanSchedule(env.pool.QueryRow(context.Background(), `SELECT `+scheduleCols+`, `+runningJobCol+` FROM task_schedules s WHERE s.id = $1::uuid`, id), &running)
	if err != nil {
		env.t.Fatalf("load schedule: %v", err)
	}
	s.RunningJobID = running
	return s
}

type jobRow struct {
	id, status, triggeredBy string
	err                     *string
	worker                  *string
	meta                    map[string]any
	startedAt               time.Time
}

func (env *engineTestEnv) runs(scheduleID string) []jobRow {
	env.t.Helper()
	rows, err := env.pool.Query(context.Background(), `
		SELECT id::text, status, COALESCE(triggered_by, ''), error, worker_id, COALESCE(metadata, '{}'::jsonb), started_at
		  FROM background_jobs WHERE schedule_id = $1::uuid ORDER BY started_at, id`, scheduleID)
	if err != nil {
		env.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (jobRow, error) {
		var j jobRow
		err := r.Scan(&j.id, &j.status, &j.triggeredBy, &j.err, &j.worker, &j.meta, &j.startedAt)
		return j, err
	})
	if err != nil {
		env.t.Fatal(err)
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// insertStampedJob inserts a running legacy job owned by worker.
func (env *engineTestEnv) insertStampedJob(worker, jobType string, cancellable bool) string {
	env.t.Helper()
	ctx := context.Background()
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		env.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.worker_id', $1, true)`, worker); err != nil {
		env.t.Fatal(err)
	}
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, cancellable) VALUES ('system', $1, 'running', $2)
		RETURNING id::text`, jobType, cancellable).Scan(&id); err != nil {
		env.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		env.t.Fatal(err)
	}
	return id
}

func TestReporterPersistsProgressReset(t *testing.T) {
	env := newEngineTestEnv(t)
	e := env.engine("reset", func(c *Config) { c.Timing.ProgressEvery = time.Hour })
	id := env.insertStampedJob(e.WorkerID(), env.key("progress"), false)
	r := &runReporter{e: e.Engine, jobID: id}
	for _, step := range []struct{ report, persisted int64 }{{10, 10}, {20, 10}, {0, 0}, {1, 0}} {
		r.SetProgress(step.report)
		var got int64
		err := env.pool.QueryRow(t.Context(), "SELECT progress_current FROM background_jobs WHERE id = $1", id).Scan(&got)
		if err != nil || got != step.persisted {
			t.Fatalf("after reporting %d: stored %d, want %d, err=%v", step.report, got, step.persisted, err)
		}
	}
}

func (env *engineTestEnv) jobStatus(id string) (string, *string, *string) {
	env.t.Helper()
	var st string
	var e, w *string
	if err := env.pool.QueryRow(context.Background(), `SELECT status, error, worker_id FROM background_jobs WHERE id = $1::uuid`, id).Scan(&st, &e, &w); err != nil {
		env.t.Fatalf("job %s: %v", id, err)
	}
	return st, e, w
}

func (env *engineTestEnv) killWorker(worker string, ago time.Duration) {
	env.t.Helper()
	if _, err := env.pool.Exec(context.Background(),
		`UPDATE task_workers SET heartbeat_at = now() - make_interval(secs => $2) WHERE worker_id = $1`, worker, ago.Seconds()); err != nil {
		env.t.Fatal(err)
	}
}

// blocker is a Run that blocks until released and reports its start.
type blocker struct {
	started chan string
	release chan struct{}
	honour  bool // return when ctx is cancelled
}

func newBlocker(honour bool) *blocker {
	return &blocker{started: make(chan string, 16), release: make(chan struct{}), honour: honour}
}

func (b *blocker) run(ctx context.Context, rc RunContext) error {
	b.started <- rc.JobID
	if b.honour {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.release:
			return nil
		}
	}
	<-b.release
	return ctx.Err()
}

func (b *blocker) waitStart(t *testing.T) string {
	t.Helper()
	select {
	case id := <-b.started:
		return id
	case <-time.After(15 * time.Second):
		t.Fatal("run did not start")
	}
	return ""
}

// ---------------------------------------------------------------------------

func TestEngine_TwoEnginesClaimFiftySchedulesOnce(t *testing.T) {
	env := newEngineTestEnv(t)
	var mu sync.Mutex
	ran := map[string]int{}
	var ids []string
	for i := range 50 {
		def := env.register(fmt.Sprintf("claim%02d", i), func(_ context.Context, rc RunContext) error {
			mu.Lock()
			ran[rc.JobID]++
			mu.Unlock()
			return nil
		})
		ids = append(ids, env.insertSchedule(def.Key, Timing{}, dueNow()))
	}
	a, b := env.engine("a"), env.engine("b")
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { a.claimPass(ctx) })
		wg.Go(func() { b.claimPass(ctx) })
	}
	wg.Wait()
	waitFor(t, "all runs completed", func() bool {
		var n int
		_ = env.pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE task_key LIKE $1 AND status = 'completed'`, env.prefix+"%").Scan(&n)
		return n == 50
	})
	for _, id := range ids {
		if r := env.runs(id); len(r) != 1 {
			t.Fatalf("schedule %s has %d runs", id, len(r))
		}
		if s := env.schedule(id); s.NextRunAt == nil || time.Until(*s.NextRunAt) < 50*time.Minute {
			t.Fatalf("schedule %s next = %v", id, s.NextRunAt)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 50 {
		t.Fatalf("ran %d runs", len(ran))
	}
}

func TestEngine_UniqueIndexConflictLeavesScheduleDue(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("uniq", func(context.Context, RunContext) error { return nil })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	legacy := env.insertStampedJob("", def.JobType, false) // same user_id/job_type, running
	a := env.engine("a")
	a.claimPass(context.Background())
	if r := env.runs(id); len(r) != 0 {
		t.Fatalf("runs = %d, want 0", len(r))
	}
	if s := env.schedule(id); s.NextRunAt == nil {
		t.Fatal("schedule must stay due")
	}
	_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'completed' WHERE id = $1::uuid`, legacy)
	a.claimPass(context.Background())
	waitFor(t, "run after conflict", func() bool { return len(env.runs(id)) == 1 })
}

func TestEngine_GeodataExclusionAgainstLegacyJob(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("geo", func(context.Context, RunContext) error { return nil }, func(d *Definition) { d.Resource = ResourceGeodata })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	legacy := env.insertStampedJob("", env.key("legacy_geodata"), false)
	a := env.engine("a")
	a.claimPass(context.Background())
	if len(env.runs(id)) != 0 {
		t.Fatal("geodata run claimed while a legacy geodata job runs")
	}
	_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'completed' WHERE id = $1::uuid`, legacy)
	// A second geodata engine run holds the slot as well.
	other := env.register("geo2", func(ctx context.Context, _ RunContext) error { <-ctx.Done(); return ctx.Err() },
		func(d *Definition) { d.Resource = ResourceGeodata })
	otherID := env.insertSchedule(other.Key, Timing{}, new(time.Now().Add(-time.Hour)))
	a.claimPass(context.Background())
	waitFor(t, "first geodata run", func() bool { return len(env.runs(otherID)) == 1 })
	if len(env.runs(id)) != 0 {
		t.Fatal("two geodata runs at once")
	}
}

func TestEngine_ConditionalCompletionAfterReap(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(false)
	def := env.register("cond", b.run, func(d *Definition) { d.Retry = []time.Duration{time.Hour} })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a, peer := env.engine("a"), env.engine("peer")
	a.claimPass(context.Background())
	jobID := b.waitStart(t)
	env.killWorker(a.WorkerID(), 10*time.Minute)
	peer.reapJobs(context.Background())
	st, errText, _ := env.jobStatus(jobID)
	if st != "failed" || errText == nil || *errText != CodeInterrupted {
		t.Fatalf("reaped run = %s %v", st, errText)
	}
	after := env.schedule(id)
	if after.NextRunAt == nil || after.ConsecutiveFailures != 1 || after.RetryAttempt != 0 {
		t.Fatalf("schedule after reap = %+v (interrupted without RetryInterrupted is final)", after)
	}
	close(b.release)
	waitFor(t, "local job gone", func() bool { return a.LocalJobCount() == 0 })
	again := env.schedule(id)
	if again.ConsecutiveFailures != 1 || !again.NextRunAt.Equal(*after.NextRunAt) {
		t.Fatalf("completion after reap updated the schedule again: %+v", again)
	}
}

func TestEngine_HeartbeatTimeoutEndsInOneCompletion(t *testing.T) {
	env := newEngineTestEnv(t)
	var calls atomic.Int32
	def := env.register("slow", func(ctx context.Context, rc RunContext) error {
		calls.Add(1)
		rc.Reporter.BeginUnit("only", 100*time.Millisecond)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		return ctx.Err()
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.claimPass(context.Background())
	waitFor(t, "run row", func() bool { return len(env.runs(id)) == 1 })
	time.Sleep(200 * time.Millisecond)
	a.heartbeatOnce(context.Background())
	a.heartbeatOnce(context.Background())
	waitFor(t, "timeout completion", func() bool { r := env.runs(id); return r[0].status == "failed" })
	r := env.runs(id)
	if *r[0].err != CodeTimeout || len(r) != 1 || calls.Load() != 1 {
		t.Fatalf("runs = %+v", r)
	}
	if s := env.schedule(id); *s.LastError != CodeTimeout || s.ConsecutiveFailures != 1 {
		t.Fatalf("schedule = %+v", s)
	}
}

func TestEngine_ScheduleRepairPerKind(t *testing.T) {
	env := newEngineTestEnv(t)
	run := func(context.Context, RunContext) error { return nil }
	for _, n := range []string{"iv", "cal", "once", "oncedone", "evidle", "evpending"} {
		env.register(n, run)
	}
	future := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	iv := env.insertSchedule(env.key("iv"), Timing{Kind: KindInterval, IntervalSeconds: 600}, nil)
	cal := env.insertSchedule(env.key("cal"), Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00", Timezone: "UTC"}, nil)
	once := env.insertSchedule(env.key("once"), Timing{Kind: KindOnce, RunAt: &future}, nil)
	onceDone := env.insertSchedule(env.key("oncedone"), Timing{Kind: KindOnce, RunAt: &future}, nil)
	evIdle := env.insertSchedule(env.key("evidle"), Timing{Kind: KindEvent, EventKey: "x"}, nil)
	evPending := env.insertSchedule(env.key("evpending"), Timing{Kind: KindEvent, EventKey: "x"}, nil)
	ctx := context.Background()
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = now() WHERE id = $1::uuid`, onceDone)
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET pending_event = '{"k":1}' WHERE id = $1::uuid`, evPending)
	a := env.engine("a")
	a.repairSchedules(ctx)
	if s := env.schedule(iv); s.NextRunAt == nil {
		t.Error("interval not repaired")
	}
	if s := env.schedule(cal); s.NextRunAt == nil || s.NextRunAt.UTC().Hour() != 3 {
		t.Errorf("calendar repaired to %v", s.NextRunAt)
	}
	if s := env.schedule(once); s.NextRunAt == nil || !s.NextRunAt.Equal(future) {
		t.Errorf("once repaired to %v", s.NextRunAt)
	}
	if s := env.schedule(onceDone); s.NextRunAt != nil {
		t.Error("a once schedule that ran must stay without due time")
	}
	if s := env.schedule(evIdle); s.NextRunAt != nil {
		t.Error("an idle event schedule must stay idle")
	}
	if s := env.schedule(evPending); s.NextRunAt == nil {
		t.Error("event with pending payload not repaired")
	}
}

func TestEngine_CancelFlagAndConflicts(t *testing.T) {
	env := newEngineTestEnv(t)
	a, b := env.engine("a"), env.engine("b")
	ctx := context.Background()

	jobID := env.insertStampedJob(a.WorkerID(), env.key("legacy"), false)
	causeCh := make(chan error, 1)
	a.GoJob(jobID, func(ctx context.Context) {
		<-ctx.Done()
		causeCh <- context.Cause(ctx)
		_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
	})
	// Requested through another instance: the flag is set, the owner cancels
	// at its next heartbeat.
	if err := b.CancelRun(ctx, jobID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	a.heartbeatOnce(ctx)
	select {
	case cause := <-causeCh:
		if !errors.Is(cause, ErrCauseCancelled) {
			t.Fatalf("cause = %v", cause)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("job not cancelled")
	}
	waitFor(t, "job ended", func() bool { st, _, _ := env.jobStatus(jobID); return st == "failed" })
	if err := b.CancelRun(ctx, jobID); err == nil {
		t.Fatal("cancel of an ended job must fail")
	} else if te, ok := AsError(err); !ok || te.Code != ErrCodeNotRunning || te.HTTPStatus() != 409 {
		t.Fatalf("err = %v", err)
	}
	plain := env.insertStampedJob(a.WorkerID(), env.key("plain"), false)
	if te, ok := AsError(b.CancelRun(ctx, plain)); !ok || te.Code != ErrCodeNotCancellable {
		t.Fatalf("non-cancellable = %v", te)
	}
	// No worker acts on a request for a row of an unstamped session: the
	// admin cancel ends it at once, as cancelled.
	unstamped := env.insertStampedJob("", env.key("unstamped"), false)
	if err := b.CancelRun(ctx, unstamped); err != nil {
		t.Fatalf("cancel unstamped: %v", err)
	}
	if st, e, _ := env.jobStatus(unstamped); st != "failed" || e == nil || *e != CodeCancelled {
		t.Fatalf("unstamped after cancel = %s %v, want failed %q", st, e, CodeCancelled)
	}
	if te, ok := AsError(b.CancelRun(ctx, unstamped)); !ok || te.Code != ErrCodeNotRunning {
		t.Fatalf("second cancel of the unstamped row = %v", te)
	}
	// A lease job belongs to its lease: never ended by a cancel.
	var lease string
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, run_params) VALUES ('system', $1, 'running', '{}'::jsonb)
		RETURNING id::text`, env.key("lease")).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	if te, ok := AsError(b.CancelRun(ctx, lease)); !ok || te.Code != ErrCodeNotCancellable {
		t.Fatalf("lease = %v", te)
	}
	if st, _, _ := env.jobStatus(lease); st != "running" {
		t.Fatalf("lease job = %s, want running", st)
	}
}

// TestEngine_UserCancelLeavesUnstampedRow: an owner's cancel does not end a
// row of an unstamped session; only the admin cancel does.
func TestEngine_UserCancelLeavesUnstampedRow(t *testing.T) {
	env := newEngineTestEnv(t)
	e := env.engine("a")
	ctx := context.Background()
	userID := env.evUser()
	var id string
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, cancellable) VALUES ($1, $2, 'running', true)
		RETURNING id::text`, userID, env.key("unstamped")).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if te, ok := AsError(e.CancelUserRun(ctx, userID, id)); !ok || te.Code != ErrCodeNotCancellable {
		t.Fatalf("owner cancel = %v", te)
	}
	if st, _, _ := env.jobStatus(id); st != "running" {
		t.Fatalf("row = %s, want running", st)
	}
}

func TestEngine_SelfFencing(t *testing.T) {
	for _, withPeer := range []bool{true, false} {
		t.Run(fmt.Sprintf("peers=%v", withPeer), func(t *testing.T) {
			env := newEngineTestEnv(t)
			// FenceAfter is longer than a heartbeat that reconnects takes, so
			// the recovered heartbeat (dated at its sending) is fresh.
			a := env.engine("a", func(c *Config) { c.Timing.FenceAfter = 500 * time.Millisecond })
			if withPeer {
				env.engine("peer")
			}
			ctx := context.Background()
			a.heartbeatOnce(ctx) // learns peersKnown
			jobID := env.insertStampedJob(a.WorkerID(), env.key("fence"), false)
			causeCh := make(chan error, 1)
			a.GoJob(jobID, func(ctx context.Context) { <-ctx.Done(); causeCh <- context.Cause(ctx) })
			a.hbFault.Store(true)
			time.Sleep(550 * time.Millisecond)
			a.heartbeatOnce(ctx)
			if !a.claimPaused() {
				t.Fatal("claiming must pause without heartbeat")
			}
			select {
			case cause := <-causeCh:
				if !withPeer {
					t.Fatalf("single instance cancelled its job: %v", cause)
				}
				if !errors.Is(cause, ErrCauseOwnershipLost) {
					t.Fatalf("cause = %v", cause)
				}
			case <-time.After(300 * time.Millisecond):
				if withPeer {
					t.Fatal("fenced instance kept its job")
				}
			}
			a.hbFault.Store(false)
			a.heartbeatOnce(ctx)
			if a.claimPaused() || a.fenced.Load() {
				t.Fatal("recovered heartbeat must resume claiming")
			}
			_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
			a.cancelLocal(jobID, ErrCauseCancelled)
		})
	}
}

func TestEngine_ShutdownBranchAndReclaim(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	since := make(chan time.Time, 4)
	def := env.register("sd", func(ctx context.Context, rc RunContext) error {
		since <- rc.ContinuesSince
		return b.run(ctx, rc)
	}, func(d *Definition) { d.Retry = []time.Duration{time.Hour} })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	_, _ = env.pool.Exec(context.Background(), `UPDATE task_schedules SET consecutive_failures = 2, last_status = 'failed' WHERE id = $1::uuid`, id)
	var notified atomic.Int32
	a := env.engine("a")
	a.hooks.NotifySystemFailure = func(context.Context, pgx.Tx, SystemFailure) error { notified.Add(1); return nil }
	ctx := context.Background()
	a.claimPass(ctx)
	first := b.waitStart(t)
	if cs := <-since; !cs.IsZero() {
		t.Fatalf("first run ContinuesSince = %v, want zero", cs)
	}
	a.BeginShutdown(ctx)
	waitFor(t, "shutdown completion", func() bool { st, _, _ := env.jobStatus(first); return st == "failed" })
	_, errText, _ := env.jobStatus(first)
	if *errText != CodeShutdown {
		t.Fatalf("error = %s", *errText)
	}
	s := env.schedule(id)
	if s.NextRunAt == nil || time.Since(*s.NextRunAt) > time.Minute || s.ConsecutiveFailures != 2 || s.RetryAttempt != 0 ||
		*s.LastStatus != "failed" || s.NextTrigger == nil || *s.NextTrigger != TriggerStart {
		t.Fatalf("schedule after shutdown = %+v", s)
	}
	if notified.Load() != 0 {
		t.Fatal("shutdown must not notify")
	}
	// A closing engine claims nothing.
	a.claimPass(ctx)
	if len(env.runs(id)) != 1 {
		t.Fatal("closing engine claimed")
	}
	other := env.engine("b")
	other.claimPass(ctx)
	second := b.waitStart(t)
	r := env.runs(id)
	if len(r) != 2 || r[1].id != second || r[1].triggeredBy != TriggerStart {
		t.Fatalf("runs = %+v", r)
	}
	cs, _ := time.Parse(time.RFC3339Nano, r[1].meta["continues_since"].(string))
	if !cs.Equal(r[0].startedAt) {
		t.Fatalf("continues_since = %v, want %v", cs, r[0].startedAt)
	}
	if got := <-since; !got.Equal(r[0].startedAt) {
		t.Fatalf("RunContext.ContinuesSince = %v, want %v", got, r[0].startedAt)
	}
	close(b.release)
	waitFor(t, "second run done", func() bool { return env.runs(id)[1].status == "completed" })
}

func TestEngine_ReaperEndsMarkedRunAsShutdown(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(false) // ignores the cancellation: cannot record its stop in time
	def := env.register("mark", b.run)
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a, peer := env.engine("a"), env.engine("peer")
	ctx := context.Background()
	a.claimPass(ctx)
	jobID := b.waitStart(t)
	a.BeginShutdown(ctx)
	env.killWorker(a.WorkerID(), 10*time.Minute)
	peer.reapJobs(ctx)
	st, errText, _ := env.jobStatus(jobID)
	if st != "failed" || *errText != CodeShutdown {
		t.Fatalf("reaped marked run = %s %v", st, errText)
	}
	s := env.schedule(id)
	if s.NextRunAt == nil || s.ConsecutiveFailures != 0 || *s.NextTrigger != TriggerStart {
		t.Fatalf("schedule = %+v", s)
	}
	close(b.release)
	// The late end of the old run locks the schedule for a moment, and a single
	// pass skips a locked one.
	waitFor(t, "end of the old run", func() bool { return a.localJob(jobID) == nil })
	peer.claimPass(ctx)
	b.waitStart(t)
}

func TestEngine_ManualWindowBypassSurvivesShutdown(t *testing.T) {
	env := newEngineTestEnv(t)
	// A window that is closed now.
	now := time.Now().UTC()
	start := now.Add(2 * time.Hour).Format("15:04")
	end := now.Add(3 * time.Hour).Format("15:04")
	env.set[SettingMaintenanceWindow] = fmt.Sprintf(`{"enabled":true,"start":%q,"end":%q}`, start, end)
	b := newBlocker(true)
	def := env.register("geo", b.run, func(d *Definition) { d.Resource = ResourceGeodata })
	id := env.insertSchedule(def.Key, Timing{}, new(now.Add(time.Hour)))
	a := env.engine("a")
	ctx := context.Background()
	adminID := uuid.NewString()
	res, err := a.AdminRunNow(ctx, id, adminID)
	if err != nil || res.Status != StatusRequested {
		t.Fatalf("run now = %+v %v", res, err)
	}
	a.claimPass(ctx)
	b.waitStart(t)
	if r := env.runs(id); r[0].triggeredBy != TriggerManual {
		t.Fatalf("triggered_by = %s", r[0].triggeredBy)
	}
	a.BeginShutdown(ctx)
	waitFor(t, "stopped", func() bool { return env.runs(id)[0].status == "failed" })
	s := env.schedule(id)
	if *s.NextTrigger != TriggerManual || !s.IgnoreWindowOnce {
		t.Fatalf("schedule = %+v", s)
	}
	bEng := env.engine("b")
	bEng.claimPass(ctx)
	b.waitStart(t)
	if r := env.runs(id); len(r) != 2 || r[1].triggeredBy != TriggerManual {
		t.Fatalf("runs after restart = %+v", r)
	}
	close(b.release)
}

func TestEngine_AutomaticRequestDeferredByWindow(t *testing.T) {
	env := newEngineTestEnv(t)
	now := time.Now().UTC()
	start := now.Add(2 * time.Hour).Format("15:04")
	end := now.Add(3 * time.Hour).Format("15:04")
	env.set[SettingMaintenanceWindow] = fmt.Sprintf(`{"enabled":true,"start":%q,"end":%q}`, start, end)
	def := env.register("geo", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Resource = ResourceGeodata
		d.Builtin = &BuiltinSchedule{Key: env.key("geo"), Timing: Timing{Kind: KindInterval, IntervalSeconds: 86400}}
	})
	id := env.insertSchedule(def.Key, Timing{Kind: KindInterval, IntervalSeconds: 86400}, new(now.Add(time.Hour)), def.Builtin.Key)
	a := env.engine("a")
	ctx := context.Background()
	if _, err := a.RequestRun(ctx, def.Builtin.Key, Automatic); err != nil {
		t.Fatal(err)
	}
	s := env.schedule(id)
	if s.IgnoreWindowOnce || s.RequestedBy != nil || *s.NextTrigger != TriggerTask {
		t.Fatalf("automatic request = %+v", s)
	}
	a.claimPass(ctx)
	s = env.schedule(id)
	if len(env.runs(id)) != 0 || s.NextRunAt == nil || s.NextRunAt.Before(now.Add(time.Hour)) || *s.NextTrigger != TriggerTask {
		t.Fatalf("deferred = %+v", s)
	}
	if got := s.NextRunAt.UTC().Format("15:04"); got != start {
		t.Fatalf("deferred to %s, want window start %s", got, start)
	}
	// Once the window is open, the run of the automatic request carries
	// triggered_by task.
	env.set[SettingMaintenanceWindow] = `{"enabled":false,"start":"00:00","end":"06:00"}`
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET next_run_at = now() - interval '1 second' WHERE id = $1::uuid`, id)
	a.claimPass(ctx)
	waitFor(t, "automatic run", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })
	if r := env.runs(id); r[0].triggeredBy != TriggerTask {
		t.Fatalf("triggered_by = %q, want %q", r[0].triggeredBy, TriggerTask)
	}
	env.set[SettingMaintenanceWindow] = fmt.Sprintf(`{"enabled":true,"start":%q,"end":%q}`, start, end)
	// A pending manual request is not replaced by an automatic one.
	if _, err := a.RequestRun(ctx, def.Builtin.Key, Manual); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RequestRun(ctx, def.Builtin.Key, Automatic); err != nil {
		t.Fatal(err)
	}
	if s := env.schedule(id); *s.NextTrigger != TriggerManual || !s.IgnoreWindowOnce {
		t.Fatalf("manual replaced = %+v", s)
	}
	// Disabled target: automatic requests leave it alone, manual ones are refused.
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET enabled = false, next_run_at = NULL, next_trigger = NULL WHERE id = $1::uuid`, id)
	if _, err := a.RequestRun(ctx, def.Builtin.Key, Automatic); err != nil {
		t.Fatalf("automatic on disabled = %v", err)
	}
	if s := env.schedule(id); s.NextRunAt != nil {
		t.Fatal("disabled target touched")
	}
	if te, ok := AsError(func() error { _, err := a.RequestRun(ctx, def.Builtin.Key, Manual); return err }()); !ok || te.HTTPStatus() != 409 {
		t.Fatalf("manual on disabled = %v", te)
	}
}

func TestEngine_OrphanWithoutCodeEndedAtSecondHeartbeat(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a")
	ctx := context.Background()
	jobID := env.insertStampedJob(a.WorkerID(), env.key("nocode"), true)
	a.heartbeatOnce(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatal("ended at the first heartbeat")
	}
	a.heartbeatOnce(ctx)
	st, errText, _ := env.jobStatus(jobID)
	if st != "failed" || *errText != CodeInterrupted {
		t.Fatalf("after second heartbeat = %s %v", st, errText)
	}
}

func TestEngine_ClosingKeepsRowsLeftForTakeover(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a")
	ctx := context.Background()
	jobID := env.insertStampedJob(a.WorkerID(), env.key("resumable"), false)
	done := make(chan struct{})
	a.GoJob(jobID, func(ctx context.Context) {
		<-ctx.Done()
		close(done) // a resumable job leaves its row running on shutdown
	})
	a.BeginShutdown(ctx)
	<-done
	waitFor(t, "local set drained", func() bool { return a.LocalJobCount() == 0 })
	a.heartbeatOnce(ctx)
	a.heartbeatOnce(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("row of a stopped resumable job ended during shutdown: %s", st)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
}

func TestEngine_ClaimDuringHeartbeatNotCancelled(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	def := env.register("race", b.run)
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	ctx := context.Background()
	// The heartbeat copied the local ids before the claim registered the run.
	before := a.localIDs()
	a.claimPass(ctx)
	jobID := b.waitStart(t)
	rows := []ownRow{{id: jobID, table: "background_jobs", cancellable: true, taskKey: &def.Key}}
	a.applyOwnership(ctx, before, rows)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatal("run judged by a stale copy")
	}
	a.applyOwnership(ctx, a.localIDs(), rows)
	a.heartbeatOnce(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatal("run cancelled by heartbeat")
	}
	close(b.release)
	waitFor(t, "done", func() bool { return env.runs(id)[0].status == "completed" })
}

func TestEngine_CompletionOnlyAfterRunReturned(t *testing.T) {
	env := newEngineTestEnv(t)
	returned := make(chan struct{})
	gate := make(chan struct{})
	def := env.register("late", func(ctx context.Context, _ RunContext) error {
		<-ctx.Done()
		<-gate
		close(returned)
		return ctx.Err()
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	ctx := context.Background()
	a.claimPass(ctx)
	waitFor(t, "run", func() bool { return len(env.runs(id)) == 1 })
	jobID := env.runs(id)[0].id
	if err := a.CancelRun(ctx, jobID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatal("completed before Run returned")
	}
	if s := env.schedule(id); s.NextRunAt != nil {
		t.Fatal("schedule due again while the run still executes")
	}
	close(gate)
	<-returned
	waitFor(t, "cancelled", func() bool { st, _, _ := env.jobStatus(jobID); return st == "failed" })
	if _, e, _ := env.jobStatus(jobID); *e != CodeCancelled {
		t.Fatalf("error = %s", *e)
	}
}

func TestEngine_RerunAfterFailingRunAndNoSecondRun(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	failing := func(ctx context.Context, rc RunContext) error {
		if err := b.run(ctx, rc); err != nil {
			return err
		}
		return errors.New("failed on purpose")
	}
	def := env.register("rerun", failing, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("rerun"), Timing: Timing{Kind: KindInterval, IntervalSeconds: 60}}
	})
	id := env.insertSchedule(def.Key, Timing{Kind: KindInterval, IntervalSeconds: 60}, dueNow(), def.Builtin.Key)
	a := env.engine("a")
	ctx := context.Background()
	a.claimPass(ctx)
	b.waitStart(t)
	// A due time passing during the run starts nothing and stays due. The
	// completion sets next_run_at to NULL at the claim, so the due time is
	// set into the past by hand to reach the active-run check of the claim.
	past := time.Now().Add(-time.Minute)
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET next_run_at = $2 WHERE id = $1::uuid`, id, past)
	for range 3 {
		a.claimPass(ctx)
	}
	if n := len(env.runs(id)); n != 1 {
		t.Fatalf("runs during the run = %d", n)
	}
	if s := env.schedule(id); s.NextRunAt == nil || !s.NextRunAt.Equal(past.Truncate(time.Microsecond)) {
		t.Fatalf("due time during the run = %v, want it left due at %v", s.NextRunAt, past)
	}
	res, err := a.RequestRun(ctx, def.Builtin.Key, Manual)
	if err != nil || res.Status != StatusQueuedAfterCurrent {
		t.Fatalf("request during run = %+v %v", res, err)
	}
	b.release <- struct{}{}
	waitFor(t, "failure", func() bool { return env.runs(id)[0].status == "failed" })
	s := env.schedule(id)
	if s.NextRunAt == nil || time.Since(*s.NextRunAt) > time.Minute || time.Until(*s.NextRunAt) > time.Second ||
		*s.NextTrigger != TriggerManual || s.RerunRequested || s.ConsecutiveFailures != 1 {
		t.Fatalf("schedule after failed run = %+v", s)
	}
	a.claimPass(ctx)
	b.waitStart(t)
	close(b.release)
}

func TestEngine_RequiredBuiltinCannotBeDisabled(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("req", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("req"), Required: true,
			Timing: Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:30"}}
	})
	a := env.engine("a")
	ctx := context.Background()
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := env.pool.QueryRow(ctx, `SELECT id::text FROM task_schedules WHERE builtin_key = $1`, def.Builtin.Key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET enabled = false, next_run_at = NULL WHERE id = $1::uuid`, id)
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	if s := env.schedule(id); !s.Enabled || s.NextRunAt == nil || s.Timing.Timezone != "UTC" {
		t.Fatalf("required built-in after restart = %+v", s)
	}
	// Seeding is idempotent.
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = env.pool.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = $1`, def.Key).Scan(&n)
	if n != 1 {
		t.Fatalf("%d schedules after seeding twice", n)
	}
}

func TestEngine_RunAtStartAndTimingFromConfig(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("start", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("start"), RunAtStart: true, TimingFromConfig: true,
			Timing: Timing{Kind: KindInterval, IntervalSeconds: 7200}}
	})
	a := env.engine("a")
	ctx := context.Background()
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	var id string
	_ = env.pool.QueryRow(ctx, `SELECT id::text FROM task_schedules WHERE builtin_key = $1`, def.Builtin.Key).Scan(&id)
	s := env.schedule(id)
	if s.NextRunAt == nil || time.Until(*s.NextRunAt) > time.Minute || *s.NextTrigger != TriggerStart {
		t.Fatalf("RunAtStart = %+v", s)
	}
	// Timing changed in the database is rewritten from the configuration.
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET interval_seconds = 600, last_run_at = now() WHERE id = $1::uuid`, id)
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	s = env.schedule(id)
	if s.Timing.IntervalSeconds != 7200 {
		t.Fatalf("timing not rewritten: %+v", s.Timing)
	}
}

func TestEngine_ResumableTakeover(t *testing.T) {
	env := newEngineTestEnv(t)
	resumeType := env.key("resumable")
	var resumed atomic.Int32
	hooks := func(e *testEngine) {
		e.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == resumeType }
		e.hooks.Resume = func(LegacyJob) { resumed.Add(1) }
	}
	dead, r1, r2 := env.engine("dead"), env.engine("r1"), env.engine("r2")
	hooks(r1)
	hooks(r2)
	ctx := context.Background()
	jobID := env.insertStampedJob(dead.WorkerID(), resumeType, true)
	// Dead for less than TakeoverAfter: left alone.
	env.killWorker(dead.WorkerID(), 100*time.Second)
	r1.reapJobs(ctx)
	if _, _, w := env.jobStatus(jobID); *w != dead.WorkerID() || resumed.Load() != 0 {
		t.Fatal("taken over before TakeoverAfter")
	}
	// Dead for longer than TakeoverAfter: two reapers take it over once.
	env.killWorker(dead.WorkerID(), 200*time.Second)
	var wgLong sync.WaitGroup
	wgLong.Go(func() { r1.reapJobs(ctx) })
	wgLong.Go(func() { r2.reapJobs(ctx) })
	wgLong.Wait()
	if st, _, w := env.jobStatus(jobID); st != "running" || resumed.Load() != 1 || (*w != r1.WorkerID() && *w != r2.WorkerID()) {
		t.Fatalf("takeover after TakeoverAfter = %s %v resumed %d", st, w, resumed.Load())
	}
	// Put it back on the dead worker for the no-row path below.
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET worker_id = $2 WHERE id = $1::uuid`, jobID, dead.WorkerID())
	// A worker that shut down in order (no row) is taken over at once, once.
	_, _ = env.pool.Exec(ctx, `DELETE FROM task_workers WHERE worker_id = $1`, dead.WorkerID())
	var wg sync.WaitGroup
	wg.Go(func() { r1.reapJobs(ctx) })
	wg.Go(func() { r2.reapJobs(ctx) })
	wg.Wait()
	st, _, w := env.jobStatus(jobID)
	if st != "running" || resumed.Load() != 2 || (*w != r1.WorkerID() && *w != r2.WorkerID()) {
		t.Fatalf("takeover = %s %v resumed %d", st, w, resumed.Load())
	}
	// Non-resumable orphans of the dead worker are failed as interrupted.
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'completed' WHERE id = $1::uuid`, jobID)
	other := env.insertStampedJob(dead.WorkerID(), env.key("other"), false)
	r1.reapJobs(ctx)
	if st, e, _ := env.jobStatus(other); st != "failed" || *e != CodeInterrupted {
		t.Fatalf("orphan = %s %v", st, e)
	}
	// Unstamped rows are never reaped.
	unstamped := env.insertStampedJob("", env.key("unstamped"), false)
	r1.reapJobs(ctx)
	if st, _, _ := env.jobStatus(unstamped); st != "running" {
		t.Fatal("unstamped row reaped")
	}
}

// An orphan a worker must not run stays for another one; so does one whose
// check fails. The worker that may run it takes it over.
func TestEngine_CanResumeLeavesTheRowForAnotherWorker(t *testing.T) {
	env := newEngineTestEnv(t)
	resumeType := env.key("resumable")
	answer := func(e *testEngine, err error) *atomic.Int32 {
		var resumed atomic.Int32
		e.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == resumeType }
		e.hooks.CanResume = func(context.Context, LegacyJob) error { return err }
		e.hooks.Resume = func(LegacyJob) { resumed.Add(1) }
		return &resumed
	}
	dead := env.engine("dead")
	unfit, failing, fit := env.engine("unfit"), env.engine("failing"), env.engine("fit")
	never := answer(unfit, fmt.Errorf("%w: test", ErrNotThisWorker))
	unknown := answer(failing, errors.New("no answer"))
	resumed := answer(fit, nil)
	ctx := context.Background()
	jobID := env.insertStampedJob(dead.WorkerID(), resumeType, true)
	env.killWorker(dead.WorkerID(), 200*time.Second)

	unfit.reapJobs(ctx)
	failing.reapJobs(ctx)
	if st, _, w := env.jobStatus(jobID); st != "running" || *w != dead.WorkerID() || never.Load()+unknown.Load() != 0 {
		t.Fatalf("job = %s on %s, resumed %d, want it left alone", st, *w, never.Load()+unknown.Load())
	}
	fit.reapJobs(ctx)
	if st, _, w := env.jobStatus(jobID); st != "running" || *w != fit.WorkerID() || resumed.Load() != 1 {
		t.Fatalf("job = %s on %s, resumed %d, want one takeover by the fit worker", st, *w, resumed.Load())
	}
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
}

func TestEngine_RunNowHookOnlyFromRunNow(t *testing.T) {
	env := newEngineTestEnv(t)
	var hook atomic.Int32
	def := env.register("hook", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.RunNow = func(context.Context) error { hook.Add(1); return nil }
		d.Builtin = &BuiltinSchedule{Key: env.key("hook"), Timing: Timing{Kind: KindInterval, IntervalSeconds: 86400}}
	})
	id := env.insertSchedule(def.Key, Timing{Kind: KindInterval, IntervalSeconds: 86400}, new(time.Now().Add(time.Hour)), def.Builtin.Key)
	a := env.engine("a")
	ctx := context.Background()
	if _, err := a.RequestRun(ctx, def.Builtin.Key, Manual); err != nil {
		t.Fatal(err)
	}
	if hook.Load() != 0 {
		t.Fatal("RequestRun called the hook")
	}
	if _, err := a.AdminRunNow(ctx, id, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if hook.Load() != 1 {
		t.Fatal("run-now did not call the hook")
	}
}

func TestEngine_PanicHiddenDeletionAndNotification(t *testing.T) {
	env := newEngineTestEnv(t)
	var notes []SystemFailure
	var mu sync.Mutex
	panics := env.register("panics", func(context.Context, RunContext) error { panic("boom") })
	hidden := env.register("hidden", func(context.Context, RunContext) error { return nil }, func(d *Definition) { d.Hidden = true })
	cancelled := env.register("cancelled", func(ctx context.Context, _ RunContext) error { <-ctx.Done(); return ctx.Err() })
	pID := env.insertSchedule(panics.Key, Timing{}, dueNow())
	hID := env.insertSchedule(hidden.Key, Timing{Kind: KindInterval, IntervalSeconds: 300}, dueNow())
	cID := env.insertSchedule(cancelled.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.hooks.NotifySystemFailure = func(_ context.Context, _ pgx.Tx, f SystemFailure) error {
		mu.Lock()
		notes = append(notes, f)
		mu.Unlock()
		return nil
	}
	ctx := context.Background()
	a.claimPass(ctx)
	waitFor(t, "panic run failed", func() bool { r := env.runs(pID); return len(r) == 1 && r[0].status == "failed" })
	if r := env.runs(pID); *r[0].err != CodePanic {
		t.Fatalf("panic error = %v", *r[0].err)
	}
	waitFor(t, "hidden run deleted", func() bool { return env.schedule(hID).LastStatus != nil })
	if r := env.runs(hID); len(r) != 0 {
		t.Fatalf("hidden successful run kept its row: %+v", r)
	}
	if s := env.schedule(hID); s.LastJobID != nil {
		t.Fatalf("schedule points at the deleted run %s", *s.LastJobID)
	}
	waitFor(t, "cancel run", func() bool { return len(env.runs(cID)) == 1 })
	if err := a.CancelRun(ctx, env.runs(cID)[0].id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "cancelled", func() bool { return env.runs(cID)[0].status == "failed" })
	mu.Lock()
	defer mu.Unlock()
	if len(notes) != 1 || notes[0].TaskKey != panics.Key {
		t.Fatalf("notifications = %+v", notes)
	}
}

func TestEngine_DiskGuardCancelsRun(t *testing.T) {
	env := newEngineTestEnv(t)
	dir := t.TempDir()
	var free atomic.Int64
	free.Store(100 << 30)
	probe := func(string) (FSStat, error) { return FSStat{Dev: 1, Free: free.Load()}, nil }
	b := newBlocker(true)
	def := env.register("guard", b.run, func(d *Definition) { d.DiskGuard = true; d.NeedsVolumes = []string{VolumeOSM} })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	env.set[SettingMinFreeDiskGB] = "10"
	a := env.engine("a", func(c *Config) { c.FSProbe = probe; c.VolumeDirs = map[string]string{VolumeOSM: dir} })
	a.claimPass(context.Background())
	b.waitStart(t)
	time.Sleep(100 * time.Millisecond)
	if env.runs(id)[0].status != "running" {
		t.Fatal("guard stopped a run with enough space")
	}
	free.Store(4 << 30)
	waitFor(t, "disk_low", func() bool { r := env.runs(id)[0]; return r.status == "failed" && *r.err == CodeDiskLow })
}

func TestEngine_StartSeedsAndRunsInstanceTasks(t *testing.T) {
	env := newEngineTestEnv(t)
	var inst atomic.Int32
	env.cat.Register(Definition{Key: env.key("inst"), Locality: Instance, InstanceEvery: 50 * time.Millisecond,
		Run: func(context.Context, RunContext) error { inst.Add(1); return errors.New("local failure") }})
	env.register("seeded", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("seeded"), Timing: Timing{Kind: KindInterval, IntervalSeconds: 600}}
	})
	a := env.engine("a")
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "instance runs", func() bool { return inst.Load() >= 3 })
	var n int
	_ = env.pool.QueryRow(context.Background(), `SELECT count(*) FROM background_jobs WHERE task_key = $1 AND status = 'failed'`, env.key("inst")).Scan(&n)
	if n != 1 {
		t.Fatalf("failed instance rows = %d, want at most one per hour", n)
	}
	_ = env.pool.QueryRow(context.Background(), `SELECT count(*) FROM task_schedules WHERE builtin_key = $1`, env.key("seeded")).Scan(&n)
	if n != 1 {
		t.Fatal("built-in not seeded")
	}
}

// The end hook runs inside the completion transaction: when the reaper ends
// a run whose worker died, and when a run ends by itself. It sees the run
// row already ended, and a failing hook does not roll the completion back.
func TestEngine_EndedHookRunsInTheCompletion(t *testing.T) {
	env := newEngineTestEnv(t)
	var (
		mu   sync.Mutex
		seen []string
	)
	hook := func(fail bool) func(*Definition) {
		return func(d *Definition) {
			key := d.Key
			d.Ended = func(ctx context.Context, tx pgx.Tx) error {
				var st string
				if err := tx.QueryRow(ctx, `SELECT status FROM background_jobs
					WHERE task_key = $1 ORDER BY started_at DESC LIMIT 1`, key).Scan(&st); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE background_jobs SET error = 'overwritten' WHERE task_key = $1`, key); err != nil {
					return err
				}
				mu.Lock()
				seen = append(seen, st)
				mu.Unlock()
				if fail {
					return errors.New("hook failed")
				}
				return nil
			}
		}
	}
	ctx := context.Background()

	// Ended by the reaper.
	b := newBlocker(false)
	def := env.register("ended", b.run, hook(false))
	env.insertSchedule(def.Key, Timing{}, dueNow())
	a, peer := env.engine("a"), env.engine("peer")
	a.claimPass(ctx)
	jobID := b.waitStart(t)
	env.killWorker(a.WorkerID(), 10*time.Minute)
	peer.reapJobs(ctx)
	if st, errText, _ := env.jobStatus(jobID); st != "failed" || errText == nil || *errText != "overwritten" {
		t.Fatalf("reaped run = %s %v (the hook's write is part of the completion)", st, errText)
	}
	close(b.release)
	waitFor(t, "local job gone", func() bool { return a.LocalJobCount() == 0 })

	// Ended by itself, with a failing hook: its write is rolled back, the
	// completion stands.
	done := env.register("ended-self", func(context.Context, RunContext) error { return nil }, hook(true))
	id := env.insertSchedule(done.Key, Timing{}, dueNow())
	peer.claimPass(ctx)
	waitFor(t, "run completed", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })
	if _, errText, _ := env.jobStatus(env.runs(id)[0].id); errText != nil {
		t.Fatalf("failing hook wrote error %q", *errText)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "failed" || seen[1] != "completed" {
		t.Fatalf("hook saw %v", seen)
	}
}

// A volume function that answers ErrNotThisWorker leaves the schedule due
// without a run; once it allows the worker, the next claim runs it.
func TestEngine_VolumesFnNotThisWorkerLeavesScheduleDue(t *testing.T) {
	env := newEngineTestEnv(t)
	var allowed atomic.Bool
	var ran atomic.Int32
	def := env.register("notthis", func(context.Context, RunContext) error { ran.Add(1); return nil },
		func(d *Definition) {
			d.VolumesFn = func(context.Context, pgx.Tx) ([]string, error) {
				if !allowed.Load() {
					return nil, fmt.Errorf("%w: test", ErrNotThisWorker)
				}
				return []string{VolumeRouting}, nil
			}
		})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	ctx := context.Background()
	a.claimPass(ctx)
	if n := len(env.runs(id)); n != 0 || ran.Load() != 0 {
		t.Fatalf("runs on a worker that must not run it = %d", n)
	}
	if s := env.schedule(id); s.NextRunAt == nil || !s.Enabled {
		t.Fatalf("schedule not left due: %+v", s)
	}
	allowed.Store(true)
	a.claimPass(ctx)
	waitFor(t, "the run", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })
}

// TestEngine_ReaperWakesAtLeaseEnd: the rows of a crashed worker are reaped
// right when its lease ends, not only at the next regular pass (an hour in
// tests). A worker still inside its lease keeps its rows.
func TestEngine_ReaperWakesAtLeaseEnd(t *testing.T) {
	env := newEngineTestEnv(t)
	dead := env.engine("dead")
	alive := env.engine("alive")
	r := env.engine("r", func(c *Config) { c.RunsTasks = false })
	ctx := context.Background()

	jobID := env.insertStampedJob(dead.WorkerID(), env.key("orphan"), false)
	aliveJob := env.insertStampedJob(alive.WorkerID(), env.key("alive"), false)
	// The dead worker's lease ends in about two seconds.
	env.killWorker(dead.WorkerID(), r.t.Lease-2*time.Second)

	if d, ok := r.nextLeaseEnd(ctx); !ok || d <= 0 || d > 3*time.Second {
		t.Fatalf("next lease end = %v %v, want about 2 s", d, ok)
	}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The first pass runs at once and leaves the row: the lease has not ended.
	time.Sleep(500 * time.Millisecond)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("row reaped before the lease ended: %s", st)
	}
	waitFor(t, "row reaped at the lease end", func() bool {
		st, _, _ := env.jobStatus(jobID)
		return st == "failed"
	})
	if st, e, _ := env.jobStatus(jobID); st != "failed" || e == nil || *e != CodeInterrupted {
		t.Fatalf("orphan = %s %v", st, e)
	}
	if st, _, _ := env.jobStatus(aliveJob); st != "running" {
		t.Fatalf("row of a live worker = %s, want running", st)
	}
}

func TestEngine_LocalOwnershipLossMarksCompletion(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("lost", func(ctx context.Context, rc RunContext) error {
		<-ctx.Done()
		return ctx.Err()
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.claimPass(t.Context())
	waitFor(t, "own run", func() bool { return a.LocalJobCount() == 1 })
	a.cancelAllLocal(ErrCauseOwnershipLost)
	waitFor(t, "local completion", func() bool { rows := env.runs(id); return len(rows) == 1 && rows[0].status == "failed" })
	row := env.runs(id)[0]
	if row.err == nil || *row.err != CodeInterrupted || row.meta["ownership_lost"] != true {
		t.Fatalf("live worker did not distinguish its own stop: %+v", row)
	}
}
