package automation

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestRuleApplicationRefreshesStaleInputs(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	var id string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,title,description,visibility,started_at) VALUES($1,'cycling','Initial','','private',now()) RETURNING id`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Only running", TriggerEvent: "on_manual_apply",
		Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"running"}]`),
		Actions:    json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"public"}}]`)})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := db.GetActivitiesAsMapBatch(ctx, owner, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.GetActivity(ctx, id)
	if err != nil || staleRuleInput(before, snapshot[id]) {
		t.Fatalf("unmodified activity marked stale: %v", err)
	}
	// Assignments can change without touching the parent timestamp.
	oldGear, newGear := "first", "second"
	snapshot[id]["gear_id"] = oldGear
	before.GearID = &oldGear
	if staleRuleInput(before, snapshot[id]) {
		t.Fatal("identical primary gear marked stale")
	}
	for _, gear := range []*string{&newGear, nil} {
		before.GearID = gear
		if !staleRuleInput(before, snapshot[id]) {
			t.Fatal("missed changed or removed primary gear")
		}
	}
	snapshot[id]["gear_id"] = nil
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET sport_type='running' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	job := RuleApplication{UserID: owner, Rules: []model.AutomationRule{*rule}, IDs: []string{id}, Reconciler: &activitysync.Reconciler{DB: db}}
	stats := &ruleStats{}
	if err := job.apply(ctx, id, snapshot[id], recordingReads{}, applyContext{trigger: string(Manual), totals: map[string]*ruleStats{rule.ID: stats}}); err != nil {
		t.Fatal(err)
	}
	if stats.matched != 1 || stats.applied != 1 {
		t.Fatalf("fresh input ignored: %+v", stats)
	}
	if err := stats.publish(ctx, db, *rule, owner, true); err != nil {
		t.Fatal(err)
	}
	for _, cause := range []error{tasks.ErrCauseShutdown, tasks.ErrCauseOwnershipLost, context.Canceled} {
		stopped, cancel := context.WithCancelCause(ctx)
		cancel(cause)
		if err := job.run(stopped); err == nil {
			t.Fatal("cancelled job succeeded")
		}
	}
	got, err := db.GetRule(ctx, rule.ID, owner)
	if err != nil || got.LastMatchedCount != 1 || got.TimesApplied != 1 {
		t.Fatalf("interrupted run overwrote metrics: %#v %v", got, err)
	}
}

func TestRuleApplicationSkipsInvalidStoredRule(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	id := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	create := model.AutomationRuleCreate{Name: "Title", TriggerEvent: "on_manual_apply", Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`), Actions: json.RawMessage(`[{"action":"set_name","params":{"template":"Tour"}}]`)}
	valid, err := db.CreateRule(ctx, owner, &create)
	if err != nil {
		t.Fatal(err)
	}
	create.Name = "Legacy"
	old, err := db.CreateRule(ctx, owner, &create)
	if err != nil {
		t.Fatal(err)
	}
	old.Conditions = json.RawMessage(`[{"field":"unknown","op":"eq","value":"x"}]`)
	if _, err := db.Pool.Exec(ctx, `UPDATE automation_rules SET conditions=$2,last_matched_count=3 WHERE id=$1`, old.ID, old.Conditions); err != nil {
		t.Fatal(err)
	}
	jobID, _, err := db.InsertRuleApplyJobGuarded(ctx, owner, "apply_rules", nil, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	job := RuleApplication{UserID: owner, JobID: jobID, Rules: []model.AutomationRule{*old, *valid}, IDs: []string{id}, Reconciler: &activitysync.Reconciler{DB: db}}
	if err := job.run(ctx); err != nil {
		t.Fatal(err)
	}
	for ruleID, want := range map[string]int{valid.ID: 1, old.ID: 3} {
		got, err := db.GetRule(ctx, ruleID, owner)
		if err != nil || int(got.LastMatchedCount) != want {
			t.Fatalf("expected %d matches, got %+v: %v", want, got, err)
		}
	}
}

func TestPreviewRuleMatchesKeepsOwnedIDsInRequestOrder(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner, other := insertAutomationTestUser(t, db, ctx), insertAutomationTestUser(t, db, ctx)
	first := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	second := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	foreign := insertTagConditionActivity(t, db, ctx, other, "cycling")
	rule := model.AutomationRule{UserID: owner, TriggerEvent: "on_import", IsActive: true,
		Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`),
		Actions:    json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"private"}}]`)}
	ids := make([]string, 501)
	for i := range ids {
		ids[i] = foreign
	}
	ids[0], ids[ruleBatchSize], ids[499], ids[500] = second, first, second, first
	got, err := PreviewRuleMatches(ctx, db, nil, owner, rule, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ActivityID != second || got[1].ActivityID != first || got[2].ActivityID != second {
		t.Fatalf("unexpected preview matches: %v", got)
	}
}
