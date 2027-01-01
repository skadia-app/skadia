package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestRefreshReservationOutcomes(t *testing.T) {
	for _, kind := range []string{"bulk", "busy", "race", "error", "gear"} {
		t.Run(kind, func(t *testing.T) {
			f := newGearToolFixture(t)
			setup, owner := f.pool, f.userID
			testdb.CleanupUserJobs(t, setup, owner)
			id := insertActivityToolActivity(t, setup, owner, "Run")
			if _, err := setup.Exec(t.Context(), "UPDATE activities SET lift_count=99 WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
			scope := "lift_stats"
			if kind == "gear" {
				scope = "gear_usage"
				if _, err := setup.Exec(t.Context(), `INSERT INTO activity_gear_assignments(activity_id,gear_id,role_key,user_id,source) VALUES($1,$2,'primary',$3,'manual')`, id, f.gearID, owner); err != nil {
					t.Fatal(err)
				}
			}
			// Lift recomputation refreshes its dependent gear in the same transaction.
			// A second gear lookup would mean the unselected scope also ran.
			gearLookups := 0
			observers := []pgx.QueryTracer{&testdb.FailStatement{Match: func(sql string, _ []any) bool {
				if kind == "race" && strings.Contains(sql, "UPDATE background_jobs") {
					t.Error("progress or completion without a reservation")
				}
				if strings.Contains(sql, "SELECT DISTINCT aga.gear_id::text") {
					gearLookups++
				}
				return false
			}}}
			if kind == "error" {
				observers = append(observers, testdb.FailQueries("INSERT INTO background_jobs"))
			}
			pool, sw := strict.Open(t, observers...)
			db := &database.DB{Pool: pool, Accounts: sw}
			ctx := dbaccount.As(t.Context(), owner)
			other := uuid.NewString()
			reserve := func(jobType string) {
				t.Helper()
				if err := (&database.DB{Pool: setup}).InsertBackgroundJobWithID(t.Context(), other, owner, jobType, nil, nil, 10); err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "bulk":
				reserve("activity_recompute_all")
			case "busy":
				reserve(derivedRefreshJobType)
			}
			confirm := agent.NewConfirmationManagerWithPool(pool, time.Minute)
			defer confirm.Close()
			tool := StartRecomputeActivitiesTool()
			done := make(chan struct{}, 1)
			run := tool.ExecuteWrite
			tool.ExecuteWrite = func(c context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
				result, err := run(c, d, user, args)
				if err != nil {
					if len(*d.AfterCommit) != 0 {
						t.Error("rejected work registered a callback")
					}
					return nil, err
				}
				if kind == "race" {
					reserve(derivedRefreshJobType)
				}
				if len(*d.AfterCommit) != 1 {
					t.Fatal("missing callback")
				}
				callback := (*d.AfterCommit)[0]
				(*d.AfterCommit)[0] = func(work context.Context) { callback(work); done <- struct{}{} }
				return result, nil
			}
			reg := NewRegistry()
			registerWorking(reg, tool)
			deps := actionDepsWithConfirm(db, owner, confirm)
			deps.Access = grantedAccess(tool.Name)
			g := NewGateway(reg, deps)
			deps.Readonly = testdb.OpenReadonly(t)
			req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: owner, ToolName: tool.Name, SessionID: uuid.NewString(), ToolCallID: "refresh"}
			req.Args, _ = json.Marshal(map[string]any{"selection_ref": previewRef(t, deps, owner, req.SessionID, `{"activity_ids":`+idList(id)+`}`), "scope": []string{scope}})
			p, err := g.PrepareAction(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if !confirm.ResolveForUser(ctx, owner, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
				t.Fatal("decision")
			}
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(prev)
			result, err := g.ExecuteConfirmedAction(ctx, p.ActionID, owner)
			if kind == "busy" {
				if err == nil || !strings.Contains(err.Error(), "already running") {
					t.Fatalf("busy: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("missing work")
				}
			}
			if strings.Contains(logs.String(), "running without job row") != (kind == "race") || strings.Contains(logs.String(), "insert job failed") != (kind == "error") {
				t.Fatalf("unexpected reservation outcome: %s", logs.String())
			}
			var count int
			if err := pool.QueryRow(ctx, "SELECT lift_count FROM activities WHERE id=$1", id).Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := 99
			if kind == "bulk" || kind == "race" {
				want = 0
			}
			if (kind == "bulk" || kind == "race" || kind == "gear") && gearLookups != 1 {
				t.Fatalf("gear lookups = %d, want 1", gearLookups)
			}
			if count != want {
				t.Fatalf("lift count = %d, want %d", count, want)
			}
			if kind == "gear" {
				var refreshed bool
				if err := setup.QueryRow(t.Context(), "SELECT total_activities=1 AND total_distance_m=5000 FROM gear WHERE id=$1", f.gearID).Scan(&refreshed); err != nil || !refreshed {
					t.Fatalf("gear usage not refreshed: %v", err)
				}
			} else if kind != "error" {
				var untouched bool
				if err := pool.QueryRow(ctx, "SELECT status='running' AND progress_current=0 AND progress_total=10 FROM background_jobs WHERE id=$1", other).Scan(&untouched); err != nil || !untouched {
					t.Fatalf("other job changed: %v", err)
				}
			}
			if kind != "busy" {
				value, _ := result.(map[string]any)
				jobID, _ := value["job_id"].(string)
				if value["status"] != "accepted" || value["activity_count"] != 1 || uuid.Validate(jobID) != nil || jobID == other {
					t.Fatalf("refresh result: %#v", result)
				}
				var status string
				var progress int
				err := pool.QueryRow(ctx, "SELECT status,progress_current FROM background_jobs WHERE id=$1 AND job_type=$2", jobID, derivedRefreshJobType).Scan(&status, &progress)
				reserved := kind == "bulk" || kind == "gear"
				if reserved && (err != nil || status != "completed" || progress != 1) || !reserved && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("own job: %s %v", status, err)
				}
			}
		})
	}
}

func TestRetroactiveRuleReservesBeforeCommit(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	owner := insertActivityToolUser(t, pool)
	testdb.CleanupUserJobs(t, pool, owner)
	rule := insertAutomationRuleToolRule(t, db, owner, "Rule")
	insertActivityToolActivity(t, pool, owner, "Run")
	other := insertActivityToolActivity(t, pool, owner, "Ride")
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type='cycling' WHERE user_id=$1 AND id=$2`, owner, other); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareApplyAutomationRuleRetroactively(ctx, readerDeps(t, db), owner, json.RawMessage(`{"rule_id":"`+rule.ID+`","sport_type":"Synthetic"}`)); !errors.Is(err, agent.ErrToolArguments) {
		t.Errorf("unknown sport: %v", err)
	}
	prepared, err := prepareApplyAutomationRuleRetroactively(ctx, readerDeps(t, db), owner, json.RawMessage(`{"rule_id":"`+rule.ID+`","sport_type":"running"}`))
	if err != nil {
		t.Fatal(err)
	}
	var callbacks []func(context.Context)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	deps := &WriteExecutionDeps{Deps: readerDeps(t, db), Tx: tx, AfterCommit: &callbacks}
	if _, err := executeApplyAutomationRuleRetroactively(ctx, deps, owner, json.RawMessage(`{"rule_id":"`+rule.ID+`"}`)); !errors.Is(err, database.ErrRuleVersionMismatch) {
		t.Fatalf("missing revision: %v", err)
	}
	args := prepared.Args
	result, err := executeApplyAutomationRuleRetroactively(ctx, deps, owner, args)
	if err != nil {
		t.Fatal(err)
	}
	if result.(map[string]any)["activity_count"] != 1 || *prepared.Preview.(*ruleConfirmationPreview).ActivityCount != 1 {
		t.Fatalf("unexpected filtered job: %v", result)
	}
	if id, err := database.GetRunningRuleApplyJobID(ctx, tx, owner); err != nil || id != "" {
		t.Fatalf("early reservation %q: %v", id, err)
	}
	if err := deps.ruleJob.reserve(ctx, db, tx, owner); err != nil {
		t.Fatal(err)
	}
	id, err := database.GetRunningRuleApplyJobID(ctx, tx, owner)
	if err != nil || id == "" || id != result.(map[string]any)["job_id"] || len(callbacks) != 1 {
		t.Fatalf("reservation %q callbacks=%d: %v", id, len(callbacks), err)
	}
	if visible, err := database.GetRunningRuleApplyJobID(ctx, pool, owner); err != nil || visible != "" {
		t.Fatalf("job visible before commit: %q %v", visible, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	existing, created, err := db.InsertRuleApplyJobGuarded(ctx, owner, "apply_rules", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("after rollback: %v", err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	deps = &WriteExecutionDeps{Deps: readerDeps(t, db), Tx: tx, AfterCommit: &callbacks}
	callbacks = nil
	if _, err := executeApplyAutomationRuleRetroactively(ctx, deps, owner, args); err != nil {
		t.Fatal(err)
	}
	if err := deps.ruleJob.reserve(ctx, db, tx, owner); err == nil || !strings.Contains(err.Error(), existing) || len(callbacks) != 1 {
		t.Fatalf("conflict: %v callbacks=%d", err, len(callbacks))
	}
}

func TestRefreshScopesStayClosed(t *testing.T) {
	var schema struct {
		Properties map[string]struct{ Items struct{ Enum []string } }
	}
	if err := json.Unmarshal(StartRecomputeActivitiesTool().InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	allowed := schema.Properties["scope"].Items.Enum
	if len(allowed) != 2 || !recomputeScopeSet(allowed)["gear_usage"] || !recomputeScopeSet(allowed)["lift_stats"] {
		t.Fatal(allowed)
	}
	args, err := decodeRecomputeArgs(json.RawMessage(`{"selection_ref":"s1:1"}`))
	if err != nil || !slices.Equal(args.Scope, allowed) {
		t.Fatal("default refresh scope disagrees with schema")
	}
	for _, tc := range []struct {
		input      []string
		gear, lift bool
	}{
		{nil, true, true}, {[]string{"other"}, false, false}, {[]string{"gear_usage", "other"}, true, false}, {[]string{"lift_stats"}, false, true},
	} {
		got := recomputeScopeSet(tc.input)
		if got["gear_usage"] != tc.gear || got["lift_stats"] != tc.lift || got["other"] {
			t.Errorf("%v: %v", tc.input, got)
		}
	}
}
