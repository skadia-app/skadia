package automation

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// countingStarter passes rule requests to an engine and counts them.
type countingStarter struct {
	e         *tasks.Engine
	calls     atomic.Int32
	requested atomic.Int32
}

func (c *countingStarter) RuleRunNow(ctx context.Context, userID, scheduleID string) (tasks.RequestResult, error) {
	c.calls.Add(1)
	res, err := c.e.RuleRunNow(ctx, userID, scheduleID)
	if err == nil && res.Status == tasks.StatusRequested {
		c.requested.Add(1)
	}
	return res, err
}

// runTaskEnv is an engine on the test database with one user task that
// offers manual schedules (never started: nothing runs), a user, and the
// automation package's starter pointed at the engine.
type runTaskEnv struct {
	t       *testing.T
	db      *database.DB
	ctx     context.Context
	engine  *tasks.Engine
	starter *countingStarter
	key     string
	user    string
}

func newRunTaskEnv(t *testing.T) *runTaskEnv {
	t.Helper()
	db, ctx := openAutomationTestDB(t)
	dsn := testdb.RequireSafeDSN(t)
	prefix := "autoruntask" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	env := &runTaskEnv{t: t, db: db, ctx: ctx, key: prefix + ".job"}
	cat := tasks.NewCatalog()
	cat.Register(tasks.Definition{Key: env.key, Run: func(context.Context, tasks.RunContext) error { return nil },
		MaxRuntime: time.Minute, Scope: tasks.ScopeUser, UserSchedulable: true, Resource: tasks.ResourceUserBulk,
		MinInterval: 7 * 24 * time.Hour, ScheduleKinds: []string{tasks.KindOnce, tasks.KindCalendar, tasks.KindManual}})
	e, err := tasks.New(db.Pool, tasks.Config{
		WorkerID: prefix, Hostname: "test-host", DatabaseURL: dsn, Catalog: cat,
		Settings: settings.NewStoreForTest(map[string]string{}),
		Metrics:  observability.NewTaskMetrics(prometheus.NewRegistry()),
	}, tasks.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	env.engine = e
	env.starter = &countingStarter{e: e}
	previous := scheduleStarter
	scheduleStarter = func() ruleScheduleStarter { return env.starter }
	env.user = insertAutomationTestUser(t, db, ctx)
	t.Cleanup(func() {
		scheduleStarter = previous
		ctx := context.Background()
		_, _ = db.Pool.Exec(ctx, `DELETE FROM background_jobs WHERE task_key = $1`, env.key)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM task_schedules WHERE task_key = $1`, env.key)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM activities WHERE user_id = $1`, env.user)
		_, _ = db.Pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, env.user)
	})
	return env
}

func (env *runTaskEnv) manualSchedule() string {
	env.t.Helper()
	s, err := env.engine.CreateUserSchedule(env.ctx, env.user, tasks.CreateScheduleInput{TaskKey: env.key, Timing: tasks.Timing{Kind: tasks.KindManual}})
	if err != nil {
		env.t.Fatal(err)
	}
	return s.ID
}

// rule inserts an active, retroactive on_import rule of the user that
// matches cycling activities and runs actions.
func (env *runTaskEnv) rule(actions string) model.AutomationRule {
	env.t.Helper()
	conditions := `[{"field":"sport_type","op":"eq","value":"cycling"}]`
	var id string
	if err := env.db.Pool.QueryRow(env.ctx, `
		INSERT INTO automation_rules (user_id, name, conditions, condition_groups, actions, trigger_event, apply_retroactively)
		VALUES ($1, 'Start job', $2::jsonb, '[]'::jsonb, $3::jsonb, 'on_import', true) RETURNING id::text`,
		env.user, conditions, actions).Scan(&id); err != nil {
		env.t.Fatalf("insert rule: %v", err)
	}
	return model.AutomationRule{ID: id, UserID: env.user, Name: "Start job", IsActive: true, TriggerEvent: "on_import",
		ApplyRetroactive: true, Conditions: json.RawMessage(conditions), Actions: json.RawMessage(actions)}
}

func (env *runTaskEnv) activity() string {
	env.t.Helper()
	id := uuid.NewString()
	if _, err := env.db.Pool.Exec(env.ctx, `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', $3)`,
		id, env.user, time.Now().UTC()); err != nil {
		env.t.Fatalf("insert activity: %v", err)
	}
	return id
}

func (env *runTaskEnv) warning(ruleID string) string {
	env.t.Helper()
	var code *string
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT last_warning_code FROM automation_rules WHERE id = $1`, ruleID).Scan(&code); err != nil {
		env.t.Fatal(err)
	}
	if code == nil {
		return ""
	}
	return *code
}

func (env *runTaskEnv) resetMarker(scheduleID string) {
	env.t.Helper()
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET last_rule_triggered_at = NULL WHERE id = $1::uuid`, scheduleID); err != nil {
		env.t.Fatal(err)
	}
}

func runTaskActions(scheduleID string) string {
	return `[{"action":"run_task","params":{"schedule_id":"` + scheduleID + `"}}]`
}

// An import of many activities, applied concurrently as several instances
// would, requests one run of the schedule.
func TestRunTaskBulkImportRequestsOneRun(t *testing.T) {
	env := newRunTaskEnv(t)
	sched := env.manualSchedule()
	rule := env.rule(runTaskActions(sched))
	allRules := []model.AutomationRule{rule}
	const n = 300
	ids := make([]string, n)
	for i := range ids {
		ids[i] = env.activity()
	}
	var wg sync.WaitGroup
	work := make(chan string)
	for range 16 {
		wg.Go(func() {
			for id := range work {
				if _, err := ApplyRulesToActivity(env.ctx, env.db, id, env.user, allRules, "on_import"); err != nil {
					t.Errorf("apply %s: %v", id, err)
				}
			}
		})
	}
	for _, id := range ids {
		work <- id
	}
	close(work)
	wg.Wait()

	if got := env.starter.calls.Load(); got != n {
		t.Fatalf("rule calls = %d, want %d", got, n)
	}
	if got := env.starter.requested.Load(); got != 1 {
		t.Fatalf("requested runs = %d, want 1", got)
	}
	var next *time.Time
	var trigger, by *string
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT next_run_at, next_trigger, requested_by::text FROM task_schedules WHERE id = $1::uuid`, sched).
		Scan(&next, &trigger, &by); err != nil {
		t.Fatal(err)
	}
	if next == nil || trigger == nil || *trigger != tasks.TriggerManual || by == nil || *by != env.user {
		t.Fatalf("schedule after the import: next=%v trigger=%v by=%v", next, trigger, by)
	}
	if w := env.warning(rule.ID); w != "" {
		t.Fatalf("warning after a granted request = %q", w)
	}
}

// run_task fires for on_import and on_enrichment_complete only; apply
// rules, the recompute's re-apply ("") and manual-apply rules never start
// jobs.
func TestRunTaskFiresOnlyForImportAndEnrichment(t *testing.T) {
	env := newRunTaskEnv(t)
	sched := env.manualSchedule()
	rule := env.rule(runTaskActions(sched))
	actions := []rules.Action{{Action: "run_task", Params: json.RawMessage(`{"schedule_id":"` + sched + `"}`)}}
	act := env.activity()
	for _, trigger := range []string{"", "on_manual_apply", "on_gear_usage_update"} {
		if _, err := applyChanges(env.ctx, env.db, act, env.user, rule, actions, map[string]any{}, applyContext{trigger: trigger, allowExternal: true}); err != nil {
			t.Fatalf("applyChanges: %v", err)
		}
	}
	if got := env.starter.calls.Load(); got != 0 {
		t.Fatalf("calls for bulk and manual triggers = %d", got)
	}
	// Apply rules over the whole rule path does not fire either.
	manualRule := rule
	manualRule.TriggerEvent = "on_manual_apply"
	if _, err := ApplyRulesToActivity(env.ctx, env.db, act, env.user, []model.AutomationRule{manualRule}, "manual"); err != nil {
		t.Fatal(err)
	}
	if got := env.starter.calls.Load(); got != 0 {
		t.Fatalf("calls for apply rules = %d", got)
	}
	if _, err := applyChanges(env.ctx, env.db, act, env.user, rule, actions, map[string]any{}, applyContext{trigger: "on_enrichment_complete", allowExternal: true}); err != nil {
		t.Fatalf("applyChanges: %v", err)
	}
	if got := env.starter.requested.Load(); got != 1 {
		t.Fatalf("requested on enrichment = %d", got)
	}
	env.resetMarker(sched)
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET next_run_at = NULL, next_trigger = NULL WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	if _, err := applyChanges(env.ctx, env.db, act, env.user, rule, actions, map[string]any{}, applyContext{trigger: "on_import", allowExternal: true}); err != nil {
		t.Fatalf("applyChanges: %v", err)
	}
	if got := env.starter.requested.Load(); got != 2 {
		t.Fatalf("requested on import = %d", got)
	}
}

// Refusals at execution set a warning with their own code; a granted
// request clears only run_task warnings, the gear action only its own.
func TestRunTaskWarningsAndScoping(t *testing.T) {
	env := newRunTaskEnv(t)
	other := insertAutomationTestUser(t, env.db, env.ctx)
	t.Cleanup(func() { _, _ = env.db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, other) })
	act := env.activity()
	apply := func(rule model.AutomationRule, actions string) {
		t.Helper()
		var list []rules.Action
		if err := json.Unmarshal([]byte(actions), &list); err != nil {
			t.Fatal(err)
		}
		if _, err := applyChanges(env.ctx, env.db, act, env.user, rule, list, map[string]any{}, applyContext{trigger: "on_import", allowExternal: true}); err != nil {
			t.Fatalf("applyChanges: %v", err)
		}
	}

	// Ownership at execution: a foreign schedule (e.g. an imported rule)
	// and a deleted one are not found.
	foreign, err := env.engine.CreateUserSchedule(env.ctx, other, tasks.CreateScheduleInput{TaskKey: env.key, Timing: tasks.Timing{Kind: tasks.KindManual}})
	if err != nil {
		t.Fatal(err)
	}
	r := env.rule(`[]`)
	apply(r, runTaskActions(foreign.ID))
	if w := env.warning(r.ID); w != ruleWarningTaskNotFound {
		t.Fatalf("foreign schedule warning = %q", w)
	}
	var foreignMarker *time.Time
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT last_rule_triggered_at FROM task_schedules WHERE id = $1::uuid`, foreign.ID).Scan(&foreignMarker); err != nil || foreignMarker != nil {
		t.Fatalf("foreign schedule touched: %v %v", foreignMarker, err)
	}
	apply(r, runTaskActions(uuid.NewString()))
	if w := env.warning(r.ID); w != ruleWarningTaskNotFound {
		t.Fatalf("missing schedule warning = %q", w)
	}

	sched := env.manualSchedule()
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET enabled = false WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	apply(r, runTaskActions(sched))
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("disabled schedule warning = %q", w)
	}
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET enabled = true, last_run_at = now() - interval '1 hour' WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	// A refusal by the run gap is normal operation: no new warning, and the
	// warning of the earlier problem stays until a request goes through.
	apply(r, runTaskActions(sched))
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("warning after a refusal by the run gap = %q", w)
	}
	// Within the hour the marker skips silently as well.
	apply(r, runTaskActions(sched))
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("warning after a marker skip = %q", w)
	}
	if got := env.starter.requested.Load(); got != 0 {
		t.Fatalf("requests within the gap = %d", got)
	}
	var event string
	if err := env.db.Pool.QueryRow(env.ctx, `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, event_key) VALUES ($1, 'user', $2::uuid, 'event', 'x') RETURNING id::text`,
		env.key, env.user).Scan(&event); err != nil {
		t.Fatal(err)
	}
	apply(r, runTaskActions(event))
	if w := env.warning(r.ID); w != ruleWarningTaskNotStartable {
		t.Fatalf("event schedule warning = %q", w)
	}
	// A once schedule (e.g. in an imported rule) is not started either.
	var once string
	if err := env.db.Pool.QueryRow(env.ctx, `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, run_at, next_run_at)
		VALUES ($1, 'user', $2::uuid, 'once', now() + interval '30 days', now() + interval '30 days') RETURNING id::text`,
		env.key, env.user).Scan(&once); err != nil {
		t.Fatal(err)
	}
	if err := env.db.ClearRuleWarningCode(env.ctx, r.ID, env.user, database.RunTaskRuleWarnings...); err != nil {
		t.Fatal(err)
	}
	apply(r, runTaskActions(once))
	if w := env.warning(r.ID); w != ruleWarningTaskNotStartable {
		t.Fatalf("once schedule warning = %q", w)
	}
	var onceMarker *time.Time
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT last_rule_triggered_at FROM task_schedules WHERE id = $1::uuid`, once).Scan(&onceMarker); err != nil || onceMarker != nil {
		t.Fatalf("once schedule touched: %v %v", onceMarker, err)
	}

	// A granted request clears the run_task warning ...
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET last_run_at = NULL WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	env.resetMarker(sched)
	apply(r, runTaskActions(sched))
	if w := env.warning(r.ID); w != "" {
		t.Fatalf("warning after a granted request = %q", w)
	}
	// ... but never a gear warning.
	if err := env.db.SetRuleWarning(env.ctx, r.ID, env.user, ruleWarningGearReferenceInvalid, "stale"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET next_run_at = NULL, next_trigger = NULL WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	env.resetMarker(sched)
	apply(r, runTaskActions(sched))
	if got := env.starter.requested.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
	if w := env.warning(r.ID); w != ruleWarningGearReferenceInvalid {
		t.Fatalf("gear warning cleared by run_task: %q", w)
	}

	// The gear action keeps a run_task warning.
	var gearID string
	if err := env.db.Pool.QueryRow(env.ctx, `INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Bike', 'bike', 'bike') RETURNING id::text`,
		env.user).Scan(&gearID); err != nil {
		t.Fatal(err)
	}
	if err := env.db.ClearRuleWarningCode(env.ctx, r.ID, env.user, database.GearRuleWarnings...); err != nil {
		t.Fatal(err)
	}
	if err := env.db.SetRuleWarning(env.ctx, r.ID, env.user, ruleWarningTaskDisabled, "x"); err != nil {
		t.Fatal(err)
	}
	apply(r, `[{"action":"set_gear","params":{"gear_id":"`+gearID+`"}}]`)
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("run_task warning cleared by the gear action: %q", w)
	}
	if err := env.db.ClearRuleWarningCode(env.ctx, r.ID, env.user, database.RunTaskRuleWarnings...); err != nil {
		t.Fatal(err)
	}
	if err := env.db.SetRuleWarning(env.ctx, r.ID, env.user, ruleWarningGearReferenceInvalid, "stale"); err != nil {
		t.Fatal(err)
	}
	apply(r, `[{"action":"set_gear","params":{"gear_id":"`+gearID+`"}}]`)
	if w := env.warning(r.ID); w != "" {
		t.Fatalf("gear warning kept by a valid gear action: %q", w)
	}
}

// One warning slot: a warning of another action is neither overwritten nor
// cleared, so a skipped gear cannot hide a run_task problem; a warning of
// the same action is replaced by the newer one.
func TestRunTaskWarningNotOverwrittenByGear(t *testing.T) {
	env := newRunTaskEnv(t)
	act := env.activity()
	r := env.rule(`[]`)
	sched := env.manualSchedule()
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE task_schedules SET enabled = false WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	apply := func(actions string) {
		t.Helper()
		var list []rules.Action
		if err := json.Unmarshal([]byte(actions), &list); err != nil {
			t.Fatal(err)
		}
		if _, err := applyChanges(env.ctx, env.db, act, env.user, r, list, map[string]any{}, applyContext{trigger: "on_import", allowExternal: true}); err != nil {
			t.Fatalf("applyChanges: %v", err)
		}
	}
	apply(runTaskActions(sched))
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("warning = %q", w)
	}
	// A retired gear is skipped: its warning does not replace the run_task one ...
	var retired, valid string
	if err := env.db.Pool.QueryRow(env.ctx, `INSERT INTO gear (user_id, name, type, scope, is_retired) VALUES ($1, 'Old', 'bike', 'bike', true) RETURNING id::text`,
		env.user).Scan(&retired); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Pool.QueryRow(env.ctx, `INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Bike', 'bike', 'bike') RETURNING id::text`,
		env.user).Scan(&valid); err != nil {
		t.Fatal(err)
	}
	apply(`[{"action":"set_gear","params":{"gear_id":"` + retired + `"}}]`)
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("run_task warning overwritten by the gear action: %q", w)
	}
	// ... and a valid gear afterwards does not clear it.
	apply(`[{"action":"set_gear","params":{"gear_id":"` + valid + `"}}]`)
	if w := env.warning(r.ID); w != ruleWarningTaskDisabled {
		t.Fatalf("run_task warning cleared after a gear overwrite attempt: %q", w)
	}
	// A newer problem of the same action replaces the older one.
	if _, err := env.db.Pool.Exec(env.ctx, `DELETE FROM task_schedules WHERE id = $1::uuid`, sched); err != nil {
		t.Fatal(err)
	}
	apply(runTaskActions(sched))
	if w := env.warning(r.ID); w != ruleWarningTaskNotFound {
		t.Fatalf("warning of the same action not replaced: %q", w)
	}
}

// Confirming or rejecting a lift re-applies the rules of an existing
// activity: run_task starts no run there, while the same rules applied for
// a completed enrichment do.
func TestRunTaskNotFiredByReapply(t *testing.T) {
	env := newRunTaskEnv(t)
	sched := env.manualSchedule()
	rule := env.rule(runTaskActions(sched))
	rule.TriggerEvent = "on_enrichment_complete"
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE automation_rules SET trigger_event = 'on_enrichment_complete' WHERE id = $1`, rule.ID); err != nil {
		t.Fatal(err)
	}
	act := env.activity()
	if _, err := ReapplyRulesToActivity(env.ctx, env.db, act, env.user, []model.AutomationRule{rule}, "on_enrichment_complete"); err != nil {
		t.Fatal(err)
	}
	if got := env.starter.calls.Load(); got != 0 {
		t.Fatalf("run_task calls on a re-apply = %d", got)
	}
	var applied, matched int
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT times_applied, last_matched_count FROM automation_rules WHERE id = $1`, rule.ID).Scan(&applied, &matched); err != nil || applied != 0 || matched != 1 {
		t.Fatalf("suppressed re-apply: applied=%d matched=%d %v", applied, matched, err)
	}
	// Positive control: the completed enrichment itself starts the run.
	if _, err := ApplyRulesToActivity(env.ctx, env.db, act, env.user, []model.AutomationRule{rule}, "on_enrichment_complete"); err != nil {
		t.Fatal(err)
	}
	if got := env.starter.requested.Load(); got != 1 {
		t.Fatalf("requests on the enrichment = %d, want 1", got)
	}
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT times_applied FROM automation_rules WHERE id = $1`, rule.ID).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("successful request: applied=%d %v", applied, err)
	}
}

// A system rule that no longer matches is retracted from its canonical
// spec; a run_task action stored in it never fires on that path.
func TestRunTaskNotFiredByRetraction(t *testing.T) {
	env := newRunTaskEnv(t)
	sched := env.manualSchedule()
	if _, err := env.db.Pool.Exec(env.ctx, `
		INSERT INTO automation_rules (user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, 'round_trip', true, 'round_trip', true, -99, '[{"field":"start_end_distance_m","op":"lte","value":200}]'::jsonb, 'and', $2::jsonb, 'on_import')`,
		env.user, runTaskActions(sched)); err != nil {
		t.Fatal(err)
	}
	act := env.activity() // no track: start_end_distance_m is unknown, the rule does not match
	if _, err := env.db.Pool.Exec(env.ctx, `UPDATE activities SET is_round_trip = true WHERE id = $1`, act); err != nil {
		t.Fatal(err)
	}
	allRules, err := env.db.ListRules(env.ctx, env.user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRulesToActivity(env.ctx, env.db, act, env.user, allRules, "on_import"); err != nil {
		t.Fatal(err)
	}
	// Without the canonical tag we cannot check for a manual assignment.
	var roundTrip bool
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT is_round_trip FROM activities WHERE id = $1`, act).Scan(&roundTrip); err != nil || !roundTrip {
		t.Fatalf("retraction without a canonical tag: is_round_trip = %v %v", roundTrip, err)
	}
	if _, err := env.db.Pool.Exec(env.ctx, `INSERT INTO tags (user_id,name,color,is_system,system_code) VALUES ($1,'Rundtour','#111111',true,'round_trip')`, env.user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = env.db.Pool.Exec(context.Background(), `UPDATE tags SET is_system=false, system_code=NULL WHERE user_id=$1`, env.user)
	})
	if _, err := ApplyRulesToActivity(env.ctx, env.db, act, env.user, allRules, "on_import"); err != nil {
		t.Fatal(err)
	}
	// Positive control: the canonical tag exists and the retraction ran.
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT is_round_trip FROM activities WHERE id = $1`, act).Scan(&roundTrip); err != nil || roundTrip {
		t.Fatalf("retraction did not run: is_round_trip = %v %v", roundTrip, err)
	}
	if got := env.starter.calls.Load(); got != 0 {
		t.Fatalf("run_task calls on the retraction path = %d", got)
	}
	var marker *time.Time
	if err := env.db.Pool.QueryRow(env.ctx, `SELECT last_rule_triggered_at FROM task_schedules WHERE id = $1::uuid`, sched).Scan(&marker); err != nil || marker != nil {
		t.Fatalf("marker after retraction = %v %v", marker, err)
	}
}

func TestRunTaskWarningMapping(t *testing.T) {
	for errCode, want := range map[string]string{
		tasks.ErrCodeRuleMarker:       "",
		tasks.ErrCodeNotFound:         ruleWarningTaskNotFound,
		tasks.ErrCodeDisabled:         ruleWarningTaskDisabled,
		tasks.ErrCodeTooSoon:          "",
		tasks.ErrCodeRunNowNotOffered: ruleWarningTaskNotStartable,
		tasks.ErrCodeRetired:          ruleWarningTaskNotStartable,
		tasks.ErrCodeUnknownTask:      ruleWarningTaskNotStartable,
		tasks.ErrCodeTaskDisabled:     ruleWarningTaskNotStartable,
	} {
		if got, _ := runTaskWarning(errCode, "id"); got != want {
			t.Errorf("%s → %q, want %q", errCode, got, want)
		}
	}
}
