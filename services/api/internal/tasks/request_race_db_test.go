package tasks

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// lockHolder is a transaction the test holds open while another statement
// waits for one of its locks.
type lockHolder struct {
	pgx.Tx
	pid int
}

func (env *engineTestEnv) beginHolder() *lockHolder {
	env.t.Helper()
	tx, err := env.pool.Begin(context.Background())
	if err != nil {
		env.t.Fatal(err)
	}
	env.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	h := &lockHolder{Tx: tx}
	if err := tx.QueryRow(context.Background(), `SELECT pg_backend_pid()`).Scan(&h.pid); err != nil {
		env.t.Fatal(err)
	}
	return h
}

func (h *lockHolder) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := h.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// waitBlockedBy waits until some session waits for a lock held by pid.
func (env *engineTestEnv) waitBlockedBy(pid int) {
	env.t.Helper()
	waitFor(env.t, "a session waiting for the held lock", func() bool {
		var blocked bool
		_ = env.pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return blocked
	})
}

// insertEngineRun inserts a running engine run of schedule id owned by worker.
func (env *engineTestEnv) insertEngineRun(worker, taskKey, scheduleID string) string {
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
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, cancellable)
		VALUES ('system', $1, 'running', $1, $2::uuid, 'schedule', 1, true) RETURNING id::text`,
		taskKey, scheduleID).Scan(&id); err != nil {
		env.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		env.t.Fatal(err)
	}
	return id
}

// requestAgainstHeldTx runs a manual run request of builtin while h holds
// the schedule lock, commits h once the request waits, and returns the
// request's answer.
func (env *engineTestEnv) requestAgainstHeldTx(e *Engine, h *lockHolder, builtin string) RequestResult {
	env.t.Helper()
	type answer struct {
		res RequestResult
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		res, err := e.RequestRun(context.Background(), builtin, Manual)
		ch <- answer{res, err}
	}()
	env.waitBlockedBy(h.pid)
	if err := h.Commit(context.Background()); err != nil {
		env.t.Fatal(err)
	}
	a := <-ch
	if a.err != nil {
		env.t.Fatalf("request: %v", a.err)
	}
	return a.res
}

// A completion that commits while the request waits for the schedule lock
// leaves no active run: the request must start one, not wait for a run that
// has already ended.
func TestEngine_RequestAfterConcurrentCompletion(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("rqdone", func(context.Context, RunContext) error { return nil })
	builtin := env.key("rqdone.builtin")
	id := env.insertSchedule(def.Key, Timing{}, nil, builtin)
	a := env.engine("a")
	jobID := env.insertEngineRun(a.WorkerID(), def.Key, id)

	h := env.beginHolder()
	h.exec(t, `UPDATE background_jobs SET status = 'completed', finished_at = now() WHERE id = $1::uuid`, jobID)
	h.exec(t, `SELECT 1 FROM task_schedules WHERE id = $1::uuid FOR UPDATE`, id)
	res := env.requestAgainstHeldTx(a.Engine, h, builtin)
	if res.Status != StatusRequested {
		t.Fatalf("status = %q, want %q", res.Status, StatusRequested)
	}
	s := env.schedule(id)
	if s.RerunRequested || s.NextRunAt == nil || s.NextTrigger == nil || *s.NextTrigger != TriggerManual {
		t.Fatalf("schedule = %+v", s)
	}
}

// A claim that commits while the request waits has started a run: the
// request must be queued after it, or the completion would overwrite it.
func TestEngine_RequestAfterConcurrentClaim(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("rqclaim", func(context.Context, RunContext) error { return nil })
	builtin := env.key("rqclaim.builtin")
	id := env.insertSchedule(def.Key, Timing{}, dueNow(), builtin)
	a := env.engine("a")

	h := env.beginHolder()
	h.exec(t, `SELECT 1 FROM task_schedules WHERE id = $1::uuid FOR UPDATE`, id)
	h.exec(t, `SELECT set_config('skadia.worker_id', $1, true)`, a.WorkerID())
	h.exec(t, `INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, cancellable)
		VALUES ('system', $1, 'running', $1, $2::uuid, 'schedule', 1, true)`, def.Key, id)
	h.exec(t, `UPDATE task_schedules SET next_run_at = NULL, last_run_at = now() WHERE id = $1::uuid`, id)
	res := env.requestAgainstHeldTx(a.Engine, h, builtin)
	if res.Status != StatusQueuedAfterCurrent {
		t.Fatalf("status = %q, want %q", res.Status, StatusQueuedAfterCurrent)
	}
	s := env.schedule(id)
	if !s.RerunRequested || !s.IgnoreWindowOnce || s.NextRunAt != nil {
		t.Fatalf("schedule = %+v", s)
	}
}

// Run-now of a task switched off by the server configuration is refused:
// the claim would leave the requested run due for good.
func TestEngine_RunNowRefusesDisabledTask(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("off", func(context.Context, RunContext) error { return nil },
		func(d *Definition) { d.Enabled = func() (bool, string) { return false, "SOME_SETTING=off" } })
	id := env.insertSchedule(def.Key, Timing{}, nil)
	a := env.engine("a")
	_, err := a.AdminRunNow(context.Background(), id, "")
	te, ok := AsError(err)
	if !ok || te.Code != ErrCodeTaskDisabled || te.HTTPStatus() != 409 {
		t.Fatalf("err = %v", err)
	}
	if s := env.schedule(id); s.NextRunAt != nil {
		t.Fatalf("refused run-now changed the schedule: %+v", s)
	}
}
