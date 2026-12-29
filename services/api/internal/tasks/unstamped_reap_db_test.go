package tasks

import (
	"context"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// goneWriterAddr is a documentation address (RFC 5737) no test session
// connects from: a row recorded with it has a writer that is gone.
const goneWriterAddr = "192.0.2.1"

// setWriter overwrites the recorded writer of a job row.
func (env *engineTestEnv) setWriter(table, id, role, addr string) {
	env.t.Helper()
	if _, err := env.pool.Exec(context.Background(),
		`UPDATE `+table+` SET writer_role = $2, writer_addr = $3::inet WHERE id = $1::uuid`, id, role, addr); err != nil {
		env.t.Fatalf("set writer: %v", err)
	}
}

// TestEngine_ReaperEndsRowsOfGoneUnstampedWriters: a running row that an
// unstamped session set running (no worker owns it) is failed as interrupted
// once no unstamped session of its writer's role and address is connected;
// while one is, and for lease jobs, the ML service's rows and rows of
// another role, it stays running.
func TestEngine_ReaperEndsRowsOfGoneUnstampedWriters(t *testing.T) {
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Report, dbaccount.Strict} {
		t.Run([]string{"off", "report", "strict"}[mode], func(t *testing.T) { checkWriterSessions(t, mode) })
	}
}

func (env *engineTestEnv) checkedEngine(mode dbaccount.Mode) *Engine {
	t := env.t
	pool, accounts := strict.OpenProbe(t, mode, nil)
	e, err := New(pool, Config{WorkerID: env.key("worker"), DatabaseURL: env.dsn, Accounts: accounts, Catalog: env.cat, Settings: env.set, RunsTasks: true, manualHeartbeat: true, Timing: EngineTiming{ReapSettle: -1}}, Hooks{UserPermitted: OwnerActive})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.RegisterWorker(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Deregister(context.Background()) })
	return e
}

func checkWriterSessions(t *testing.T, mode dbaccount.Mode) {
	env := newEngineTestEnv(t)
	r := env.checkedEngine(mode)
	ctx := context.Background()
	var role string
	if err := env.pool.QueryRow(ctx, `SELECT session_user::text`).Scan(&role); err != nil {
		t.Fatal(err)
	}

	// Written by this test's own unstamped pool, whose sessions stay
	// connected: the writer may still run the job.
	live := env.insertStampedJob("", env.key("live"), false)
	gone := env.insertStampedJob("", env.key("gone"), false)
	env.setWriter("background_jobs", gone, role, goneWriterAddr)
	otherRole := env.insertStampedJob("", env.key("other_role"), false)
	env.setWriter("background_jobs", otherRole, role+"_other", goneWriterAddr)
	var lease, ml string
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, run_params) VALUES ('system', $1, 'running', '{}'::jsonb)
		RETURNING id::text`, env.key("lease")).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	env.setWriter("background_jobs", lease, role, goneWriterAddr)
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status) VALUES ($1, $2, 'running')
		RETURNING id::text`, env.prefix, foreignServiceJobType).Scan(&ml); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1::uuid`, ml)
	})
	env.setWriter("background_jobs", ml, role, goneWriterAddr)

	userID := env.evUser()
	imports := map[string]string{}
	for _, table := range []string{"garmin_import_jobs", "strava_import_jobs"} {
		var id string
		if err := env.pool.QueryRow(ctx, `
			INSERT INTO `+table+` (user_id, source_path, status, started_at, current_module) VALUES ($1::uuid, '/tmp/x', 'running', now(), 'gear: 2/5')
			RETURNING id::text`, userID).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", table, err)
		}
		t.Cleanup(func() { _, _ = env.pool.Exec(context.Background(), `DELETE FROM `+table+` WHERE id = $1::uuid`, id) })
		env.setWriter(table, id, role, goneWriterAddr)
		imports[table] = id
	}
	liveImports := map[string]string{}
	for table := range imports {
		var id string
		if err := env.pool.QueryRow(ctx, `INSERT INTO `+table+` (user_id,source_path,status,started_at) VALUES ($1::uuid, '/tmp/y', 'running',now()) RETURNING id::text`, userID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = env.pool.Exec(context.Background(), `DELETE FROM `+table+` WHERE id=$1::uuid`, id) })
		liveImports[table] = id
	}

	r.ReapOnce(ctx)

	if st, e, _ := env.jobStatus(gone); st != "failed" || e == nil || *e != CodeInterrupted {
		t.Fatalf("row of a gone writer = %s %v, want failed %q", st, e, CodeInterrupted)
	}
	for name, id := range map[string]string{"live writer": live, "other role": otherRole, "lease job": lease, "ML service row": ml} {
		if st, _, _ := env.jobStatus(id); st != "running" {
			t.Errorf("%s = %s, want running", name, st)
		}
	}
	importStatus := func(table, id string) (string, string) {
		t.Helper()
		var st, errs string
		if err := env.pool.QueryRow(ctx, `SELECT status, COALESCE(errors::text, '') || COALESCE(current_module,'') FROM `+table+` WHERE id = $1::uuid`, id).
			Scan(&st, &errs); err != nil {
			t.Fatal(err)
		}
		return st, errs
	}
	for table, id := range imports {
		if st, errs := importStatus(table, id); st != "failed" || errs != `["interrupted"]` {
			t.Errorf("%s of a gone writer = %s %s, want failed with the interrupted message", table, st, errs)
		}
	}
	for table, id := range liveImports {
		if st, _ := importStatus(table, id); st != "running" {
			t.Errorf("%s of a live writer = %s, want running", table, st)
		}
	}
}

func TestReapOnlyExpiredPeerSessions(t *testing.T) {
	env := newEngineTestEnv(t)
	e := env.checkedEngine(dbaccount.Strict)
	ctx := dbaccount.System(t.Context(), dbaccount.Jobs)
	peer := &Engine{cfg: Config{WorkerID: env.key("peer"), DatabaseURL: env.dsn, Accounts: e.cfg.Accounts}}
	conn, err := peer.hbConnect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err = env.pool.Exec(t.Context(), `INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ($1,'peer',true,'{}')`, peer.WorkerID()); err != nil {
		t.Fatal(err)
	}
	own, err := e.hbConnect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = own.Close(ctx) }()
	reap := func() {
		t.Helper()
		if _, err := own.Exec(ctx, "SELECT public.skadia_reap_worker_sessions($1)", e.leaseSeconds()); err != nil {
			t.Fatal(err)
		}
	}
	reap()
	if err := conn.Ping(ctx); err != nil {
		t.Fatalf("live peer: %v", err)
	}
	env.killWorker(peer.WorkerID(), time.Hour)
	env.killWorker(e.WorkerID(), time.Hour)
	reap()
	waitFor(t, "expired peer disconnect", func() bool { return conn.Ping(ctx) != nil })
	if err := own.Ping(ctx); err != nil {
		t.Fatalf("own connection: %v", err)
	}
}
