package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Hold a registered job before its first unit, so cancellation is deterministic.
type heldJob struct {
	id  string
	run func(context.Context)
}

type holdJobs chan heldJob

func (h holdJobs) Go(id string, fn func(context.Context)) { h <- heldJob{id, fn} }
func (holdJobs) IsClosed() bool                           { return false }

type reservationTrace struct {
	t    *testing.T
	ids  []string
	pids []uint32
}

func (s *reservationTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "INSERT INTO background_jobs") || len(data.Args) != 6 || data.Args[1] != database.JobTypeApplyRule {
		return ctx
	}
	pg := conn.PgConn()
	rows, err := pg.Exec(ctx, "SELECT current_user").ReadAll()
	if err != nil || len(rows) != 1 || len(rows[0].Rows) != 1 || string(rows[0].Rows[0][0]) != dbrole.ForDatabase("skadia_account", conn.Config().Database) || pg.TxStatus() != 'T' {
		s.t.Error("reservation outside account transaction")
	}
	s.ids = append(s.ids, *data.Args[5].(*string))
	s.pids = append(s.pids, pg.PID())
	return ctx
}
func (*reservationTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRuleJobAfterConfirmation(t *testing.T) {
	old := tasks.Default()
	t.Cleanup(func() { tasks.SetDefault(old) })
	for _, kind := range []string{"direct", "cancel", "conflict", "reservation error", "later manual", "retry", "off", "cancel wait", "long wait"} {
		t.Run(kind, func(t *testing.T) {
			setup, owner := executionEnvelopeTestDB(t)
			rule := insertAutomationRuleToolRule(t, setup, owner, "Retroactive")
			activity := insertActivityToolActivity(t, setup.Pool, owner, "Run")
			if kind == "later manual" {
				if _, err := setup.Pool.Exec(t.Context(), "UPDATE activities SET has_gps=true,is_indoor=true WHERE id=$1", activity); err != nil {
					t.Fatal(err)
				}
			}
			trace := &reservationTrace{t: t}
			fail := &testdb.FailStatement{Match: func(sql string, args []any) bool {
				return kind == "retry" && strings.Contains(sql, "UPDATE agent_audit_log") && len(args) > 1 && args[1] == "executed"
			}}
			pool, sw := strict.Open(t, trace, fail)
			off := kind == "off" || strings.HasSuffix(kind, " wait")
			if off {
				pool, sw = strict.OpenProbe(t, dbaccount.Off, nil)
			}
			worker := uuid.NewString()
			cfg := pool.Config()
			cfg.ConnConfig.RuntimeParams["skadia.worker_id"] = worker
			stamped, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer stamped.Close()
			db := &database.DB{Pool: stamped, Accounts: sw}
			if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
				t.Fatal(err)
			}
			defer db.ReadonlyPool.Close()
			jobs := make(holdJobs, 2)
			engine, err := tasks.New(stamped, tasks.Config{WorkerID: worker, Spawner: jobs}, tasks.Hooks{})
			if err != nil {
				t.Fatal(err)
			}
			if kind == "direct" {
				tasks.SetDefault(nil)
			} else {
				tasks.SetDefault(engine)
			}
			t.Cleanup(func() {
				_, _ = setup.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id=$1", owner)
			})
			var manual string
			if kind == "conflict" {
				var created bool
				manual, created, err = setup.InsertRuleApplyJobGuarded(t.Context(), owner, database.JobTypeApplyRules, nil, nil, 1)
				if err != nil || !created {
					t.Fatal("manual reservation", err)
				}
			}
			reg := NewRegistry()
			tool := ApplyAutomationRuleRetroactivelyTool()
			run := tool.ExecuteWrite
			calls := 0
			started := make(chan string, 4)
			var attempts []string
			var sessions []uint32
			tool.ExecuteWrite = func(c context.Context, d *WriteExecutionDeps, id string, args json.RawMessage) (any, error) {
				calls++
				result, err := run(c, d, id, args)
				if err == nil {
					if len(*d.AfterCommit) != 1 {
						return nil, fmt.Errorf("%d callbacks in one attempt", len(*d.AfterCommit))
					}
					attempt, hook := d.ruleJob.id, (*d.AfterCommit)[0]
					(*d.AfterCommit)[0] = func(work context.Context) { started <- attempt; hook(work) }
					attempts = append(attempts, attempt)
					sessions = append(sessions, d.Tx.Conn().PgConn().PID())
				}
				if err == nil && kind == "reservation error" {
					d.ruleJob.id = "invalid"
				}
				return result, err
			}
			registerWorking(reg, tool)
			confirm := agent.NewConfirmationManagerWithPool(stamped, time.Minute)
			defer confirm.Close()
			deps := actionDepsWithConfirm(db, owner, confirm)
			deps.Access = grantedAccess(tool.Name)
			deps.Readonly = db.ReadonlyPool
			g := NewGateway(reg, deps)
			var launches sync.WaitGroup
			g.launchSaved = launches.Go
			req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: owner, ToolName: tool.Name, SessionID: uuid.NewString(), ToolCallID: "rule", Args: json.RawMessage(`{"rule_id":"` + strings.ToUpper(rule.ID) + `"}`)}
			p, err := g.PrepareAction(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			own := dbaccount.As(t.Context(), owner)
			if !confirm.ResolveForUser(own, owner, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
				t.Fatal("resolve")
			}
			execute := func(ctx context.Context) (any, error) { return g.ExecuteConfirmedAction(ctx, p.ActionID, owner) }
			var result any
			if strings.HasSuffix(kind, " wait") {
				result, err = runBlockedReservation(t, setup, owner, kind == "cancel wait", execute)
			} else {
				request, cancel := context.WithCancel(own)
				result, err = execute(request)
				cancel()
			}
			launches.Wait()
			if err != nil && len(started) != 0 {
				t.Fatal("callback after failed execution")
			}
			if kind == "retry" {
				fail.Require(t)
				if calls != 2 || len(attempts) != 2 || attempts[0] == attempts[1] || !slices.Equal(attempts, trace.ids) || !slices.Equal(sessions, trace.pids) {
					t.Fatalf("unexpected retry: %v / %v / %v", attempts, trace.ids, err)
				}
				var n int
				if err := setup.Pool.QueryRow(t.Context(), "SELECT count(*) FROM background_jobs WHERE id=$1", attempts[0]).Scan(&n); err != nil || n != 0 {
					t.Fatal("first reservation survived rollback", err)
				}
			} else if calls != 1 {
				t.Fatalf("executed %d times: %v", calls, err)
			}
			if kind == "cancel wait" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled insert: %v", err)
				}
				if got, err := database.GetRunningRuleApplyJobID(t.Context(), setup.Pool, owner); err != nil || got != "" || len(jobs) != 0 {
					t.Fatalf("work after cancellation: %v %v", got, err)
				}
				return
			}
			if kind == "conflict" || kind == "reservation error" {
				var pg *pgconn.PgError
				if err == nil || kind == "conflict" && (manual == "" || !strings.Contains(err.Error(), manual)) || kind == "reservation error" && (!errors.As(err, &pg) || pg.Code != "22P02") {
					t.Fatalf("reservation error: %v", err)
				}
				status, err := g.GetActionStatus(t.Context(), p.ActionID, owner)
				if err != nil || status.Status != ActionStatusError {
					t.Fatalf("failed audit: %v %v", status, err)
				}
				got, err := database.GetRunningRuleApplyJobID(t.Context(), setup.Pool, owner)
				if err != nil || got != manual || len(jobs) != 0 || engine.LocalJobCount() != 0 {
					t.Fatalf("unexpected job: %s %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			id := result.(map[string]any)["job_id"].(string)
			replay, err := execute(own)
			launches.Wait()
			if err != nil || replay.(map[string]any)["job_id"] != id {
				t.Fatalf("saved job %s, replay=%v err=%v", id, replay, err)
			}
			if len(started) != 1 || <-started != id {
				t.Fatalf("expected one callback for %s", id)
			}
			var entity string
			if err := setup.Pool.QueryRow(t.Context(), "SELECT entity_id FROM background_jobs WHERE id=$1", id).Scan(&entity); err != nil || entity != strings.ToUpper(rule.ID) || id != attempts[len(attempts)-1] {
				t.Fatalf("stored rule reference %q, err=%v", entity, err)
			}
			if kind != "direct" {
				if len(jobs) != 1 {
					t.Fatalf("registered jobs = %d, want 1", len(jobs))
				}
				job := <-jobs
				if job.id != id {
					t.Fatal("different reservation")
				}
				if kind == "later manual" {
					if err := setup.CompleteBackgroundJob(t.Context(), id, false, ""); err != nil {
						t.Fatal(err)
					}
					later, created, err := setup.InsertRuleApplyJobGuarded(t.Context(), owner, database.JobTypeApplyRules, nil, nil, 2)
					if err != nil || !created {
						t.Fatal("new reservation", err)
					}
					job.run(t.Context())
					var untouched bool
					if err := setup.Pool.QueryRow(t.Context(), "SELECT status='running' AND progress_current=0 AND NOT cancellable FROM background_jobs WHERE id=$1", later).Scan(&untouched); err != nil || !untouched {
						t.Fatalf("new reservation changed: %v", err)
					}
					var completed, indoor bool
					if err := setup.Pool.QueryRow(t.Context(), "SELECT j.status='completed' AND j.progress_current=1,a.is_indoor FROM background_jobs j JOIN activities a ON a.user_id::text=j.user_id WHERE j.id=$1 AND a.id=$2", id, activity).Scan(&completed, &indoor); err != nil || !completed || indoor {
						t.Fatalf("registered work: completed=%v indoor=%v err=%v", completed, indoor, err)
					}
					return
				}
				if kind == "cancel" {
					if err := engine.CancelRun(dbaccount.System(t.Context(), dbaccount.Jobs), id); err != nil {
						t.Fatal(err)
					}
				}
				job.run(t.Context())
			}
			waitForRuleJob(t, setup, id, owner, kind == "cancel", kind != "direct")
		})
	}
}

func waitForRuleJob(t *testing.T, setup *database.DB, id, owner string, cancelled, registered bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		var status, reason string
		var cancellable bool
		var progress int
		err := setup.Pool.QueryRow(ctx, `SELECT status,COALESCE(error,''),cancellable,progress_current
			FROM background_jobs WHERE user_id=$1 AND id=$2 AND job_type='rule_apply'`, owner, id).Scan(&status, &reason, &cancellable, &progress)
		if err != nil {
			t.Fatal(err)
		}
		if status == "running" {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if cancellable != registered || (cancelled && (status != "failed" || reason != tasks.CodeCancelled)) || (!cancelled && (status != "completed" || progress != 1)) {
			t.Fatalf("status=%s progress=%d cancellable=%v reason=%s", status, progress, cancellable, reason)
		}
		return
	}
}

func runBlockedReservation(t *testing.T, setup *database.DB, owner string, abort bool, execute func(context.Context) (any, error)) (any, error) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	defer stop()
	tx, err := setup.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err = tx.Exec(ctx, `INSERT INTO background_jobs(user_id,job_type,status,progress_total) VALUES ($1,'apply_rules','running',1)`, owner); err != nil {
		t.Fatal(err)
	}
	request, cancel := context.WithCancel(dbaccount.As(ctx, owner))
	defer cancel()
	type outcome struct {
		result any
		err    error
	}
	done := make(chan outcome, 1)
	go func() { v, err := execute(request); done <- outcome{v, err} }()
	for {
		var waiting bool
		if err := setup.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)) AND query LIKE '%INSERT INTO background_jobs%')`, int32(tx.Conn().PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("finished before reservation: %v", got.err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if abort {
		cancel()
	} else {
		select {
		case got := <-done:
			t.Fatalf("finished while blocked: %v", got.err)
		case <-time.After(actionCompletionTimeout + 200*time.Millisecond):
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-done:
		return got.result, got.err
	case <-time.After(5 * time.Second):
		t.Fatal("reservation did not finish")
	}
	return nil, nil
}
