package tasks

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Lease jobs (background_jobs rows with run_params) belong to whichever
// process holds their lease, not to the worker that inserted them: the
// engine must never reap, take over, fence or shut them down. These tests
// insert and claim them through the database layer the lease runner uses.

// workerDB opens a pool whose sessions carry the worker identity, like the
// server's pool of that worker.
func (env *engineTestEnv) workerDB(worker string) *database.DB {
	env.t.Helper()
	db, err := database.NewForWorker(context.Background(), env.dsn, worker)
	if err != nil {
		env.t.Fatal(err)
	}
	env.t.Cleanup(db.Close)
	return db
}

// insertLeaseJob inserts an unclaimed lease job of type env.key(name).
func (env *engineTestEnv) insertLeaseJob(db *database.DB, name string) string {
	env.t.Helper()
	id, ok, err := db.InsertLeaseJob(context.Background(), SystemUserID, env.key(name), []byte(`{}`))
	if err != nil || !ok {
		env.t.Fatalf("insert lease job %s: ok=%v err=%v", name, ok, err)
	}
	return id
}

// claimLease claims the lease job of type env.key(name) for holder.
func (env *engineTestEnv) claimLease(holder, name string, ttl time.Duration) *database.LeaseJob {
	env.t.Helper()
	db := &database.DB{Pool: env.pool}
	j, err := db.ClaimLeaseJob(context.Background(), holder, []string{env.key(name)}, ttl)
	if err != nil || j == nil {
		env.t.Fatalf("claim %s: job=%v err=%v", name, j, err)
	}
	return j
}

// insertStampedRun inserts a running, not cancellable run of the scheduled
// job taskKey owned by worker.
func (env *engineTestEnv) insertStampedRun(worker, taskKey string) string {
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
		INSERT INTO background_jobs (user_id, job_type, status, task_key) VALUES ('system', $1, 'running', $1)
		RETURNING id::text`, taskKey).Scan(&id); err != nil {
		env.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		env.t.Fatal(err)
	}
	return id
}

// leaseRow is everything the engine could change on a lease job row.
func (env *engineTestEnv) leaseRow(id string) string {
	env.t.Helper()
	var status, errText, worker, lockedBy, meta string
	var leaseUntil, updatedAt *time.Time
	if err := env.pool.QueryRow(context.Background(), `
		SELECT status, COALESCE(error, ''), COALESCE(worker_id, '<none>'), COALESCE(locked_by, ''),
		       lease_until, COALESCE(metadata, '{}'::jsonb)::text, updated_at
		  FROM background_jobs WHERE id = $1::uuid`, id).
		Scan(&status, &errText, &worker, &lockedBy, &leaseUntil, &meta, &updatedAt); err != nil {
		env.t.Fatalf("lease job %s: %v", id, err)
	}
	return fmt.Sprintf("status=%s error=%q worker=%s locked_by=%q lease_until=%v metadata=%s updated_at=%v",
		status, errText, worker, lockedBy, leaseUntil, meta, updatedAt)
}

func TestEngine_ReaperLeavesLeaseJobsToTheirLease(t *testing.T) {
	env := newEngineTestEnv(t)
	dead, reaper := env.engine("dead"), env.engine("reaper")
	ctx := context.Background()

	// Inserted by the server process of the worker that dies below.
	deadDB := env.workerDB(dead.WorkerID())
	live := env.insertLeaseJob(deadDB, "lease_live")
	expired := env.insertLeaseJob(deadDB, "lease_expired")
	idle := env.insertLeaseJob(deadDB, "lease_idle")
	// Another process holds the lease of live; the holder of expired is gone.
	env.claimLease("other-process", "lease_live", time.Hour)
	env.claimLease("gone-process", "lease_expired", time.Hour)
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET lease_until = now() - interval '1 minute' WHERE id = $1::uuid`, expired); err != nil {
		t.Fatal(err)
	}
	// Negative control: a plain job of the same worker.
	legacy := env.insertStampedJob(dead.WorkerID(), env.key("legacy"), false)

	leaseIDs := []string{live, expired, idle}
	before := map[string]string{}
	for _, id := range leaseIDs {
		if _, _, w := env.jobStatus(id); w != nil {
			t.Errorf("lease job %s stamped with worker %q", id, *w)
		}
		before[id] = env.leaseRow(id)
	}
	if _, _, w := env.jobStatus(legacy); w == nil || *w != dead.WorkerID() {
		t.Fatalf("plain job worker = %v, want %s", w, dead.WorkerID())
	}

	// The worker died long ago, then its row is gone as well: full reaper
	// passes for both.
	deadDB.Close()
	env.killWorker(dead.WorkerID(), 10*time.Minute)
	reaper.ReapOnce(ctx)
	if _, err := env.pool.Exec(ctx, `DELETE FROM task_workers WHERE worker_id = $1`, dead.WorkerID()); err != nil {
		t.Fatal(err)
	}
	reaper.ReapOnce(ctx)

	for _, id := range leaseIDs {
		if after := env.leaseRow(id); after != before[id] {
			t.Fatalf("reaper changed lease job %s:\n before %s\n after  %s", id, before[id], after)
		}
	}
	if st, e, _ := env.jobStatus(legacy); st != "failed" || e == nil || *e != CodeInterrupted {
		t.Fatalf("plain job of the dead worker = %s %v, want failed %s", st, e, CodeInterrupted)
	}

	// The lease alone decides who runs them: the next process claims the
	// idle and the expired job, never the one with a live lease.
	db := &database.DB{Pool: env.pool}
	types := []string{env.key("lease_live"), env.key("lease_expired"), env.key("lease_idle")}
	claimed := map[string]bool{}
	for range 3 {
		j, err := db.ClaimLeaseJob(ctx, "next-process", types, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if j == nil {
			break
		}
		claimed[j.ID] = true
	}
	if len(claimed) != 2 || !claimed[expired] || !claimed[idle] {
		t.Fatalf("claimed = %v, want the expired %s and the idle %s", claimed, expired, idle)
	}
}

func TestEngine_FencingAndShutdownLeaveLeaseJobsAlone(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a", func(c *Config) { c.Timing.FenceAfter = 300 * time.Millisecond })
	peer := env.engine("peer")
	ctx := context.Background()
	a.heartbeatOnce(ctx) // learns peersKnown

	// A lease job inserted by a's server process and run by a's lease runner.
	lease := env.insertLeaseJob(env.workerDB(a.WorkerID()), "lease")
	env.claimLease(a.WorkerID()+"/lease-runner", "lease", time.Hour)
	before := env.leaseRow(lease)

	// Negative control: a plain cancellable job of a, run in its local job set.
	own := env.insertStampedJob(a.WorkerID(), env.key("own"), true)
	causeCh := make(chan error, 1)
	a.GoJob(own, func(ctx context.Context) { <-ctx.Done(); causeCh <- context.Cause(ctx) })

	check := func(step string) {
		t.Helper()
		if after := env.leaseRow(lease); after != before {
			t.Fatalf("%s changed the lease job:\n before %s\n after  %s", step, before, after)
		}
	}

	// Positive control for the heartbeat: a cancellable own row without code
	// behind it.
	orphan := env.insertStampedJob(a.WorkerID(), env.key("orphan"), true)

	// Heartbeats look at the own rows (an own row without code behind it
	// is ended at the second look).
	a.heartbeatOnce(ctx)
	a.heartbeatOnce(ctx)
	check("heartbeat")
	if st, e, _ := env.jobStatus(orphan); st != "failed" || e == nil || *e != CodeInterrupted {
		t.Fatalf("own row without code after two heartbeats = %s %v, want failed %s", st, e, CodeInterrupted)
	}

	// Self-fencing cancels the local job set only.
	a.hbFault.Store(true)
	time.Sleep(350 * time.Millisecond)
	a.heartbeatOnce(ctx)
	select {
	case cause := <-causeCh:
		if !errors.Is(cause, ErrCauseOwnershipLost) {
			t.Fatalf("own job cause = %v", cause)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fencing kept the own job")
	}
	check("fencing")
	a.hbFault.Store(false)
	a.heartbeatOnce(ctx)

	// Positive control for the shutdown marking: a run of a scheduled job
	// owned by a.
	run := env.insertStampedRun(a.WorkerID(), env.key("run"))

	// Shutdown marks and cancels the engine's own runs only.
	a.BeginShutdown(ctx)
	check("shutdown")
	var marked bool
	if err := env.pool.QueryRow(ctx, `SELECT COALESCE(metadata ? 'shutdown_at', false) FROM background_jobs WHERE id = $1::uuid`, run).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("shutdown did not mark the own run")
	}

	// a is gone: its plain job is reaped, the lease job is not.
	env.killWorker(a.WorkerID(), 10*time.Minute)
	peer.reapJobs(ctx)
	check("reaper")
	if st, _, _ := env.jobStatus(own); st != "failed" {
		t.Fatalf("own plain job after a died = %s, want failed", st)
	}
}
