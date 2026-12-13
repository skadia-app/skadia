package database

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// rulesRunTaskSchedule inserts a schedule (scope user when userID is set,
// else system) of kind and returns its id.
func rulesRunTaskSchedule(t *testing.T, pool *pgxpool.Pool, userID, kind string, interactive bool) string {
	t.Helper()
	scope := "system"
	var owner, eventKey, runAt, intervalS any
	if userID != "" {
		scope, owner = "user", userID
	}
	switch kind {
	case "event":
		eventKey = "rules.run_task.changed"
	case "once":
		runAt = time.Now().Add(48 * time.Hour)
	case "interval":
		intervalS = 7 * 24 * 3600
	}
	var id string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, event_key, run_at, interval_seconds, interactive)
		VALUES ('rulestest.run_task', $1, $2::uuid, $3, $4, $5, $6, $7) RETURNING id::text`,
		scope, owner, kind, eventKey, runAt, intervalS, interactive).Scan(&id); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM task_schedules WHERE id = $1::uuid`, id) })
	return id
}

func runTaskAction(scheduleID string) string {
	return `[{"action":"run_task","params":{"schedule_id":"` + scheduleID + `"}}]`
}

// Create and update accept only the owner's own, startable user schedule;
// a disabled one is accepted (the run is refused when the rule fires).
func TestRuleRunTaskReferencesOwnStartableSchedules(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	other := rulesSafetyUser(t, pool)

	own := rulesRunTaskSchedule(t, pool, owner, "manual", false)
	disabled := rulesRunTaskSchedule(t, pool, owner, "manual", false)
	if _, err := pool.Exec(ctx, `UPDATE task_schedules SET enabled = false WHERE id = $1::uuid`, disabled); err != nil {
		t.Fatal(err)
	}
	interval := rulesRunTaskSchedule(t, pool, owner, "interval", false)
	retired := rulesRunTaskSchedule(t, pool, owner, "manual", false)
	if _, err := pool.Exec(ctx, `UPDATE task_schedules SET retired = true WHERE id = $1::uuid`, retired); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"own": own, "disabled": disabled, "interval": interval} {
		if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
			Name: name, Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(runTaskAction(id)),
		}); err != nil {
			t.Fatalf("CreateRule %s: %v", name, err)
		}
	}

	refused := map[string]string{
		"foreign":     rulesRunTaskSchedule(t, pool, other, "manual", false),
		"system":      rulesRunTaskSchedule(t, pool, "", "manual", false),
		"interactive": rulesRunTaskSchedule(t, pool, owner, "once", true),
		"event":       rulesRunTaskSchedule(t, pool, owner, "event", false),
		"once":        rulesRunTaskSchedule(t, pool, owner, "once", false),
		"retired":     retired,
		"missing":     uuid.NewString(),
	}
	for name, id := range refused {
		t.Run(name, func(t *testing.T) {
			_, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
				Name: name, Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(runTaskAction(id)),
			})
			if !errors.Is(err, ErrInvalidRuleReference) || err.Error() != "invalid rule reference: task_schedule" {
				t.Fatalf("CreateRule error = %v, want ErrInvalidRuleReference", err)
			}
		})
	}
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":` + runTaskAction(refused["foreign"]) + `}]`
	if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "branch", Branches: json.RawMessage(branches)}); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("CreateRule branches error = %v, want ErrInvalidRuleReference", err)
	}

	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "update", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(runTaskAction(own)),
	})
	if err != nil {
		t.Fatal(err)
	}
	foreign := json.RawMessage(runTaskAction(refused["foreign"]))
	if _, err := db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Actions: &foreign}); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("UpdateRule error = %v, want ErrInvalidRuleReference", err)
	}
	// A deleted schedule keeps the action; edits that leave the actions
	// alone still save.
	if _, err := pool.Exec(ctx, `DELETE FROM task_schedules WHERE id = $1::uuid`, own); err != nil {
		t.Fatal(err)
	}
	name := "renamed"
	if got, err := db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Name: &name}); err != nil || got == nil || got.Name != name {
		t.Fatalf("rename after schedule deletion = %+v %v", got, err)
	}
}

// ClearRuleWarningCode clears only warnings of the given codes.
func TestClearRuleWarningCodeKeepsOtherCodes(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "warn", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	code := func() *string {
		t.Helper()
		var c *string
		if err := pool.QueryRow(ctx, `SELECT last_warning_code FROM automation_rules WHERE id = $1`, rule.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := db.SetRuleWarning(ctx, rule.ID, owner, "task_disabled", "x"); err != nil {
		t.Fatal(err)
	}
	if err := db.ClearRuleWarningCode(ctx, rule.ID, owner, "gear_reference_invalid"); err != nil {
		t.Fatal(err)
	}
	if c := code(); c == nil || *c != "task_disabled" {
		t.Fatalf("code after clearing another code = %v", c)
	}
	if err := db.ClearRuleWarningCode(ctx, rule.ID, owner, "task_not_found", "task_disabled"); err != nil {
		t.Fatal(err)
	}
	if c := code(); c != nil {
		t.Fatalf("code after clearing it = %v", *c)
	}
}

// A run_task reference the rule already stores is kept on every save, even
// when its schedule was deleted, retired, changed its kind or is foreign
// (an imported rule); a new or changed reference is checked in full.
func TestRuleRunTaskUpdateKeepsStoredReference(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	other := rulesSafetyUser(t, pool)

	for _, broken := range []string{"deleted", "retired", "once", "foreign"} {
		t.Run(broken, func(t *testing.T) {
			sched := rulesRunTaskSchedule(t, pool, owner, "manual", false)
			var ruleID string
			if broken == "foreign" {
				sched = rulesRunTaskSchedule(t, pool, other, "manual", false)
				// An imported rule keeps the id of its source schedule.
				if err := pool.QueryRow(ctx, `INSERT INTO automation_rules (user_id, name, conditions, actions)
					VALUES ($1, 'imported', $2::jsonb, $3::jsonb) RETURNING id::text`,
					owner, rulesSafetyConditions, runTaskAction(sched)).Scan(&ruleID); err != nil {
					t.Fatal(err)
				}
			} else {
				rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
					Name: broken, Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(runTaskAction(sched)),
				})
				if err != nil {
					t.Fatal(err)
				}
				ruleID = rule.ID
				var change string
				switch broken {
				case "deleted":
					change = `DELETE FROM task_schedules WHERE id = $1::uuid`
				case "retired":
					change = `UPDATE task_schedules SET retired = true WHERE id = $1::uuid`
				case "once":
					change = `UPDATE task_schedules SET kind = 'once', run_at = now() + interval '2 days' WHERE id = $1::uuid`
				}
				if _, err := pool.Exec(ctx, change, sched); err != nil {
					t.Fatal(err)
				}
			}
			// The editor sends the stored action back with every save.
			same := json.RawMessage(runTaskAction(sched))
			name := "renamed " + broken
			got, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Name: &name, Actions: &same})
			if err != nil || got == nil || got.Name != name {
				t.Fatalf("save with the stored reference = %+v %v", got, err)
			}
			// Upper case is the same reference.
			upper := json.RawMessage(runTaskAction(strings.ToUpper(sched)))
			if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Actions: &upper}); err != nil {
				t.Fatalf("save with the stored reference in upper case: %v", err)
			}
			// Adding a broken reference next to it is refused.
			bad := rulesRunTaskSchedule(t, pool, owner, "event", false)
			both := json.RawMessage(`[{"action":"run_task","params":{"schedule_id":"` + sched + `"}},` +
				`{"action":"run_task","params":{"schedule_id":"` + bad + `"}}]`)
			if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Actions: &both}); !errors.Is(err, ErrInvalidRuleReference) {
				t.Fatalf("new broken reference error = %v, want ErrInvalidRuleReference", err)
			}
		})
	}
}

// A changed run_task or gear reference clears the stale warning of its own
// action and keeps the other action's; an unchanged reference keeps it.
func TestRuleUpdateClearsStaleWarningOfChangedReference(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	s1 := rulesRunTaskSchedule(t, pool, owner, "manual", false)
	s2 := rulesRunTaskSchedule(t, pool, owner, "manual", false)
	g1 := rulesSafetyGear(t, pool, owner, "One")
	g2 := rulesSafetyGear(t, pool, owner, "Two")
	actions := func(sched, gear string) *json.RawMessage {
		raw := json.RawMessage(`[{"action":"run_task","params":{"schedule_id":"` + sched + `"}},` +
			`{"action":"set_gear","params":{"gear_id":"` + gear + `"}}]`)
		return &raw
	}
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "both", Conditions: json.RawMessage(rulesSafetyConditions), Actions: *actions(s1, g1),
	})
	if err != nil {
		t.Fatal(err)
	}
	warning := func() string {
		t.Helper()
		var c *string
		if err := pool.QueryRow(ctx, `SELECT last_warning_code FROM automation_rules WHERE id = $1`, rule.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		if c == nil {
			return ""
		}
		return *c
	}
	set := func(code string) {
		t.Helper()
		if err := db.ClearRuleWarningCode(ctx, rule.ID, owner, append(GearRuleWarnings, RunTaskRuleWarnings...)...); err != nil {
			t.Fatal(err)
		}
		if err := db.SetRuleWarning(ctx, rule.ID, owner, code, "x"); err != nil {
			t.Fatal(err)
		}
	}
	update := func(a *json.RawMessage) {
		t.Helper()
		name := "both"
		if _, err := db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Name: &name, Actions: a}); err != nil {
			t.Fatal(err)
		}
	}

	set(RuleWarningTaskNotFound)
	update(actions(s1, g1))
	if w := warning(); w != RuleWarningTaskNotFound {
		t.Fatalf("unchanged references cleared the warning: %q", w)
	}
	update(actions(s1, g2))
	if w := warning(); w != RuleWarningTaskNotFound {
		t.Fatalf("a gear change cleared the run_task warning: %q", w)
	}
	update(actions(s2, g2))
	if w := warning(); w != "" {
		t.Fatalf("a changed schedule kept the run_task warning: %q", w)
	}

	set(RuleWarningGearReferenceInvalid)
	update(actions(s1, g2))
	if w := warning(); w != RuleWarningGearReferenceInvalid {
		t.Fatalf("a schedule change cleared the gear warning: %q", w)
	}
	update(actions(s1, g1))
	if w := warning(); w != "" {
		t.Fatalf("a changed gear kept the gear warning: %q", w)
	}
}

// One warning slot: SetRuleWarning replaces a warning of the same family
// and leaves a warning of another family in place.
func TestSetRuleWarningKeepsOtherFamily(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "slot", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	code := func() string {
		t.Helper()
		var c *string
		if err := pool.QueryRow(ctx, `SELECT last_warning_code FROM automation_rules WHERE id = $1`, rule.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		if c == nil {
			return ""
		}
		return *c
	}
	steps := []struct{ set, want string }{
		{RuleWarningTaskDisabled, RuleWarningTaskDisabled},
		{RuleWarningGearReferenceInvalid, RuleWarningTaskDisabled},
		{RuleWarningTaskNotFound, RuleWarningTaskNotFound},
	}
	for _, step := range steps {
		if err := db.SetRuleWarning(ctx, rule.ID, owner, step.set, "x"); err != nil {
			t.Fatal(err)
		}
		if got := code(); got != step.want {
			t.Fatalf("after setting %s: %q, want %q", step.set, got, step.want)
		}
	}
	if err := db.ClearRuleWarningCode(ctx, rule.ID, owner, GearRuleWarnings...); err != nil {
		t.Fatal(err)
	}
	if got := code(); got != RuleWarningTaskNotFound {
		t.Fatalf("gear clear removed the run_task warning: %q", got)
	}
	if err := db.ClearRuleWarningCode(ctx, rule.ID, owner, RunTaskRuleWarnings...); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRuleWarning(ctx, rule.ID, owner, RuleWarningGearReferenceInvalid, "x"); err != nil {
		t.Fatal(err)
	}
	if got := code(); got != RuleWarningGearReferenceInvalid {
		t.Fatalf("empty slot not set: %q", got)
	}
}
