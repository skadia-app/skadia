package tasks

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestClaimedUserRunKeepsOwnerAndContext(t *testing.T) {
	const owner = "00000000-0000-4000-8000-000000000001"
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	reporter := &noopReporter{}
	started := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	wantErr := errors.New("ordinary callback result")
	cr := claimedRun{
		jobID: "job", userID: owner, scope: ScopeUser, triggeredBy: TriggerStart,
		params: []byte(`{"mode":"standard"}`), event: []byte(`{"areas":["example"]}`),
		continuesSince: started,
	}
	cr.def = &Definition{Scope: ScopeUser, Run: func(runCtx context.Context, rc RunContext) error {
		if got, ok := dbaccount.Viewer(runCtx); !ok || got != owner {
			t.Errorf("callback did not retain its established owner")
		}
		if rc.JobID != cr.jobID || rc.UserID != owner || rc.TriggeredBy != cr.triggeredBy ||
			string(rc.Params) != string(cr.params) || string(rc.Event) != string(cr.event) ||
			rc.Reporter != reporter || rc.Period != cr.period || !rc.ContinuesSince.Equal(started) {
			t.Errorf("callback metadata did not match the claimed run")
		}
		if context.Cause(runCtx) != nil {
			t.Error("callback context began cancelled")
		}
		cancel(ErrCauseShutdown)
		if !errors.Is(context.Cause(runCtx), ErrCauseShutdown) {
			t.Error("callback lost the job cancellation cause")
		}
		return wantErr
	}}
	if err, panicked := cr.run(ctx, reporter); err != wantErr || panicked {
		t.Fatalf("callback result = %v, %v; want %v, false", err, panicked, wantErr)
	}
}

func TestClaimedRunFailureLog(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	cr := claimedRun{jobID: "sample-job", def: &Definition{Key: "sample-task"}}
	failure := &pgconn.PgError{Severity: "ERROR", Code: "22000", Message: "example detail"}
	out := cr.outcome(t.Context(), failure, false)
	if out.code != "" || out.errorText() != "internal error" {
		t.Fatal(out)
	}
	for line := range strings.Lines(buf.String()) {
		if strings.Contains(line, "tasks: run failed") && strings.Contains(line, "task=sample-task") && strings.Contains(line, "job_id=sample-job") && strings.Contains(line, failure.Error()) {
			return
		}
	}
	t.Fatal(buf.String())
}

func TestStoredWorkModes(t *testing.T) {
	const owner = "00000000-0000-4000-8000-000000000001"
	const other = "00000000-0000-4000-8000-000000000002"
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Report, dbaccount.Strict} {
		for _, tc := range []struct {
			name              string
			scope, user       string
			missing, conflict bool
		}{
			{"owner", ScopeUser, owner, false, false},
			{"empty", ScopeUser, "", true, false},
			{"placeholder", ScopeUser, SystemUserID, true, false},
			{"zero", ScopeUser, "00000000-0000-0000-0000-000000000000", true, false},
			{"wrong scope", ScopeSystem, SystemUserID, false, true},
			{"no origin", ScopeSystem, SystemUserID, true, false},
		} {
			t.Run([]string{"off", "report", "strict"}[mode]+"/"+tc.name, func(t *testing.T) {
				s := dbaccount.NewSwitch(mode)
				ran := false
				d := &Definition{Scope: ScopeUser, Run: func(ctx context.Context, _ RunContext) error {
					ran = true
					id, bound := dbaccount.Viewer(ctx)
					if bound != (tc.user == owner) || bound && id != owner {
						t.Errorf("unexpected owner %q", id)
					}
					return nil
				}}
				if tc.scope == ScopeSystem && !tc.conflict {
					d.Scope = ScopeSystem
				}
				cr := claimedRun{accounts: s, scope: tc.scope, userID: tc.user, def: d}
				err, panicRun := cr.run(dbaccount.System(t.Context(), dbaccount.Jobs), noopReporter{})
				rejected := tc.missing && mode == dbaccount.Strict || tc.conflict && mode != dbaccount.Off
				if panicRun || ran == rejected || (err != nil) != rejected || rejected && !IsPermanent(err) {
					t.Fatalf("ran=%t, err=%v", ran, err)
				}
				if (s.Reports() > 0) != (mode != dbaccount.Off && (tc.missing || tc.conflict)) {
					t.Fatal(s.ReportCounts())
				}
			})
		}
		sw := dbaccount.NewSwitch(mode)
		for _, origin := range []dbaccount.WorkOrigin{database.JobOrigin(database.JobTypeValueCheck), {Source: dbaccount.StoredObject}} {
			_, err := origin.Bind(t.Context(), sw, owner, other)
			if errors.Is(err, dbaccount.ErrCrossed) != (mode != dbaccount.Off) {
				t.Fatal(mode, err)
			}
		}
	}
}

func TestDirectWorkKeepsRestrictions(t *testing.T) {
	env := newEngineTestEnv(t)
	e := env.checkedEngine(dbaccount.Strict)
	owner := env.addUser("UTC")
	previous := Default()
	t.Cleanup(func() { SetDefault(previous) })
	for _, engine := range []*Engine{nil, e} {
		SetDefault(engine)
		id := env.insertStampedJob(e.WorkerID(), env.key("direct"), false)
		parent, cancel := context.WithCancel(dbaccount.AsReadOnly(dbaccount.AsAgent(dbaccount.As(t.Context(), owner))))
		cancel()
		done := make(chan error, 1)
		GoJobContext(parent, id, func(ctx context.Context) {
			var bound bool
			err := e.pool.QueryRow(ctx, `SELECT current_user=skadia_db_role('skadia_tool_ro') AND current_setting('app.current_user_id')=$1`, owner).Scan(&bound)
			if err == nil && (!bound || engine != nil && e.localJob(id) == nil) {
				err = errors.New("lost restriction or registration")
			}
			done <- err
		})
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("job did not run")
		}
		if _, err := env.pool.Exec(t.Context(), "UPDATE background_jobs SET status='completed' WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScheduledWorkRoles(t *testing.T) {
	env := newEngineTestEnv(t)
	e := env.checkedEngine(dbaccount.Strict)
	owner := env.addUser("UTC")
	user := env.registerUserTask("user", func(ctx context.Context, rc RunContext) error {
		var ok bool
		err := e.pool.QueryRow(ctx, `SELECT current_user=skadia_db_role('skadia_account') AND current_setting('app.current_user_id')=$1`, owner).Scan(&ok)
		if err != nil || !ok || rc.UserID != owner {
			t.Errorf("user callback: %t %v", ok, err)
		}
		rc.Reporter.SetTotal(1)
		rc.Reporter.SetProgress(1)
		return err
	})
	check := func(ctx context.Context, q database.Querier, role string) error {
		var ok bool
		err := q.QueryRow(ctx, "SELECT current_user=skadia_db_role($1)", role).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("%s: %t %v", role, ok, err)
		}
		return err
	}
	ended := make(chan bool, 1)
	maps := env.register("maps", func(ctx context.Context, _ RunContext) error {
		return check(ctx, e.pool, "sk_task_maps")
	}, func(d *Definition) {
		d.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps}
		d.VolumesFn = func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			if tx == nil {
				return nil, errors.New("second checkout during claim")
			}
			return nil, check(ctx, tx, "sk_task_settings")
		}
		d.Ended = func(ctx context.Context, tx pgx.Tx) error {
			err := check(ctx, tx, "sk_task_maps")
			ended <- true
			return err
		}
	})
	start, err := e.StartUserRun(dbaccount.As(t.Context(), owner), owner, user.Key, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := env.insertSchedule(maps.Key, Timing{}, dueNow())
	e.claimPass(t.Context())
	for _, schedule := range []string{id, start.ScheduleID} {
		waitFor(t, "scheduled completion", func() bool {
			rows := env.runs(schedule)
			return len(rows) == 1 && rows[0].status == "completed" && e.LocalJobCount() == 0
		})
	}
	if len(ended) != 1 {
		t.Fatal("missing completion hook")
	}
	ran := false
	instance := &Definition{Scope: ScopeSystem, Work: dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Cleanup}, Run: func(ctx context.Context, _ RunContext) error {
		ran = true
		return check(ctx, e.pool, "sk_task_cleanup")
	}}
	e.runInstance(e.loopsCtx, instance)
	if !ran {
		t.Fatal("instance work did not run")
	}
}

func TestTakeoverKeepsStoredOwner(t *testing.T) {
	env := newEngineTestEnv(t)
	e := env.checkedEngine(dbaccount.Strict)
	owner := env.addUser("UTC")
	kind := env.key("takeover")
	id := env.insertStampedJob(env.key("gone"), kind, true)
	if _, err := env.pool.Exec(t.Context(), "UPDATE background_jobs SET user_id=$1 WHERE id=$2", owner, id); err != nil {
		t.Fatal(err)
	}
	var resumed []LegacyJob
	e.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == kind }
	e.hooks.Resume = func(j LegacyJob) { resumed = append(resumed, j) }
	e.ReapOnce(t.Context())
	e.ReapOnce(t.Context())
	if len(resumed) != 1 || resumed[0].ID != id || resumed[0].UserID != owner {
		t.Fatal("expected one resume with the stored account")
	}
}
