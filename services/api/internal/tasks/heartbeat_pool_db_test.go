package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// When the dedicated heartbeat connection cannot be opened while the
// worker pool works, the heartbeat goes through the pool: the worker keeps
// its lease, claiming does not pause and fencing does not stop its jobs.
func TestEngine_HeartbeatFallsBackToThePool(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a", func(c *Config) {
		// Nothing listens there: every attempt to open the heartbeat
		// connection fails at once.
		c.DatabaseURL = "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=2"
		c.Timing.FenceAfter = 500 * time.Millisecond
	})
	env.engine("peer")
	ctx := context.Background()
	a.heartbeatOnce(ctx) // learns peersKnown
	jobID := env.insertStampedJob(a.WorkerID(), env.key("poolhb"), false)
	causeCh := make(chan error, 1)
	a.GoJob(jobID, func(ctx context.Context) { <-ctx.Done(); causeCh <- context.Cause(ctx) })
	env.killWorker(a.WorkerID(), time.Minute)

	time.Sleep(550 * time.Millisecond)
	a.heartbeatOnce(ctx)
	if age := env.heartbeatAge(a.WorkerID()); age > 5*time.Second {
		t.Fatalf("heartbeat age = %v, want a fresh heartbeat through the pool", age)
	}
	if a.claimPaused() || a.fenced.Load() {
		t.Fatal("a worker whose pool works paused claiming or fenced itself")
	}
	a.checkFencing()
	select {
	case cause := <-causeCh:
		t.Fatalf("job of a worker whose pool works was stopped: %v", cause)
	case <-time.After(100 * time.Millisecond):
	}
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
	a.cancelLocal(jobID, ErrCauseCancelled)
	if cause := <-causeCh; !errors.Is(cause, ErrCauseCancelled) {
		t.Fatalf("cause = %v", cause)
	}
}

func TestHeartbeatIdentity(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := t.Context()
	s := dbaccount.NewSwitch(dbaccount.Report)
	e := &Engine{pool: env.pool, cfg: Config{WorkerID: env.key("heartbeat"), DatabaseURL: env.dsn, Accounts: s}}
	defer e.dropHBLocked()
	var worker string
	err := e.hbDo(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, "SELECT current_setting('skadia.worker_id')").Scan(&worker)
	})
	if err != nil || worker != e.WorkerID() || s.Reports() != 1 {
		t.Fatalf("heartbeat: %v, reports %v", err, s.ReportCounts())
	}
	err = e.hbDo(ctx, func(c *pgx.Conn) error {
		_, err := c.Exec(dbaccount.AsGuest(ctx), "SELECT 1")
		return err
	})
	if !errors.Is(err, dbaccount.ErrIdentity) || s.Reports() != 2 {
		t.Fatalf("refusal: %v, reports %v", err, s.ReportCounts())
	}
}

func TestHeartbeatReconnectWithIdentity(t *testing.T) {
	env := newEngineTestEnv(t)
	pool, s := strict.Open(t)
	ctx := t.Context()
	e, err := New(pool, Config{WorkerID: env.key("pulse"), DatabaseURL: env.dsn, Accounts: s, manualHeartbeat: true, Catalog: env.cat, Settings: env.set}, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.RegisterWorker(ctx); err != nil {
		t.Fatal(err)
	}
	defer e.Deregister(ctx)
	var pid uint32
	for range 2 {
		if _, err = e.heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		if e.hbConn == nil || pid == e.hbConn.PgConn().PID() {
			t.Fatal("expected a fresh dedicated connection")
		}
		pid = e.hbConn.PgConn().PID()
		var ok bool
		if err = e.hbConn.QueryRow(dbaccount.System(ctx, dbaccount.Jobs),
			"SELECT current_setting('skadia.worker_id')=$1 AND current_user=skadia_db_role('sk_task_jobs')", e.WorkerID()).Scan(&ok); err != nil || !ok {
			t.Fatal("worker binding", err)
		}
		e.dropHBLocked()
	}
}

func TestDiskGuardMeasuresTheDatabase(t *testing.T) {
	env := newEngineTestEnv(t)
	pool, s := strict.Open(t)
	e, err := New(pool, Config{WorkerID: env.key("size"), DatabaseURL: env.dsn, Accounts: s, manualHeartbeat: true, Catalog: env.cat, Settings: env.set}, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(dbaccount.System(t.Context(), dbaccount.Jobs), time.Second)
	defer cancel()
	if peak := e.diskGuard(ctx, &Definition{}, &localJob{}); peak <= 0 {
		t.Errorf("size %d", peak)
	}
}
