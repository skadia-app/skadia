package database

import (
	"context"
	"encoding/json"
	"errors"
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
	var owner, eventKey, runAt any
	if userID != "" {
		scope, owner = "user", userID
	}
	switch kind {
	case "event":
		eventKey = "rules.run_task.changed"
	case "once":
		runAt = time.Now().Add(48 * time.Hour)
	}
	var id string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, event_key, run_at, interactive)
		VALUES ('rulestest.run_task', $1, $2::uuid, $3, $4, $5, $6) RETURNING id::text`,
		scope, owner, kind, eventKey, runAt, interactive).Scan(&id); err != nil {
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
	for name, id := range map[string]string{"own": own, "disabled": disabled} {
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
		"missing":     uuid.NewString(),
	}
	for name, id := range refused {
		t.Run(name, func(t *testing.T) {
			_, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
				Name: name, Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(runTaskAction(id)),
			})
			if !errors.Is(err, ErrInvalidRuleReference) {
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
		Name: "warn", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(`[]`),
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
