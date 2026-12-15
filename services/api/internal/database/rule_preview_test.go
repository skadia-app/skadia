package database

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestLoadRuleForPreviewReadonlyRLS(t *testing.T) {
	db, userA := chatPrefsTestDB(t)
	_, userB := chatPrefsTestDB(t)
	ctx := context.Background()

	rule, err := db.CreateRule(ctx, userA, &model.AutomationRuleCreate{
		Name:       "Preview Rule",
		Conditions: []byte(rulesSafetyConditions),
		Actions:    []byte(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	readonly := agentAuditReadonlyPool(t)
	got, err := LoadRuleForPreview(ctx, readonly, userA, rule.ID)
	if err != nil {
		t.Fatalf("LoadRuleForPreview userA: %v", err)
	}
	if got == nil || got.ID != rule.ID {
		t.Fatalf("preview rule = %#v, want %s", got, rule.ID)
	}

	got, err = LoadRuleForPreview(ctx, readonly, userB, rule.ID)
	if err != nil {
		t.Fatalf("LoadRuleForPreview userB: %v", err)
	}
	if got != nil {
		t.Fatalf("foreign rule visible: %#v", got)
	}
}

func TestAutomationRulesReadonlyRequiresGUCAndCannotWrite(t *testing.T) {
	db, userID := chatPrefsTestDB(t)
	ctx := context.Background()
	rule, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:       "Readonly Rule",
		Conditions: []byte(rulesSafetyConditions),
		Actions:    []byte(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	readonly := agentAuditReadonlyPool(t)
	var count int
	err = readonly.QueryRow(ctx, `SELECT count(*) FROM automation_rules`).Scan(&count)
	if err == nil && count != 0 {
		t.Fatalf("readonly without GUC visible rows = %d, want 0 or error", count)
	}

	if _, err := readonly.Exec(ctx, "SELECT set_config('app.current_user_id', $1, false)", userID); err != nil {
		t.Fatalf("set readonly RLS context: %v", err)
	}
	if err := readonly.QueryRow(ctx, `SELECT count(*) FROM automation_rules WHERE id = $1`, rule.ID).Scan(&count); err != nil {
		t.Fatalf("readonly select: %v", err)
	}
	if count != 1 {
		t.Fatalf("readonly visible rows = %d, want 1", count)
	}
	if _, err := readonly.Exec(ctx, `UPDATE automation_rules SET name = 'forged' WHERE id = $1`, rule.ID); err == nil {
		t.Fatal("readonly UPDATE succeeded, want permission/RLS failure")
	}
}

func TestAutomationRuleAPIsWorkWithForcedRLS(t *testing.T) {
	db, userID := chatPrefsTestDB(t)
	ctx := context.Background()

	rule, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:       "RLS API Rule",
		Conditions: []byte(rulesSafetyConditions),
		Actions:    []byte(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	rules, err := db.ListRules(ctx, userID)
	if err != nil {
		t.Fatalf("ListRules: %v", err)
	}
	if len(rules) != 1 || rules[0].ID != rule.ID || rule.Version != 1 || rules[0].Version != 1 || rule.UpdatedAt.IsZero() {
		t.Fatalf("ListRules = %#v, want rule %s", rules, rule.ID)
	}

	name := "RLS API Rule Updated"
	updated, err := db.UpdateRule(ctx, rule.ID, userID, &model.AutomationRuleUpdate{Name: &name})
	if err != nil {
		t.Fatalf("UpdateRule: %v", err)
	}
	if updated == nil || updated.Name != name || updated.Version != 2 || !updated.UpdatedAt.After(rule.UpdatedAt) {
		t.Fatalf("updated rule = %#v", updated)
	}
	if err := db.IncrementRuleApplied(ctx, rule.ID, userID); err != nil {
		t.Fatalf("IncrementRuleApplied: %v", err)
	}
	count := 2
	if err := db.SetRuleEvaluation(ctx, rule.ID, userID, &count); err != nil {
		t.Fatalf("SetRuleEvaluation: %v", err)
	}
	current, err := db.GetRule(ctx, rule.ID, userID)
	if err != nil || current.Version != updated.Version || !current.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Fatalf("evaluation changed revision: %#v, %v", current, err)
	}
	if err := db.DeleteRule(ctx, rule.ID, userID); err != nil {
		t.Fatalf("DeleteRule: %v", err)
	}
}

func TestRuleEffortComparisonKeepsFormerRanks(t *testing.T) {
	db, user := chatPrefsTestDB(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var id, seg, version string
	if err := tx.QueryRow(ctx, `INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,now(),'cycling') RETURNING id::text`, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO segments(created_by,name,sport_group,segment_type)VALUES($1,'Synthetic','cycling','standard') RETURNING id::text`, user).Scan(&seg); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO segment_versions(segment_id,version_number,track,valid_from,created_by)
 VALUES($1,1,ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)',4326),CURRENT_DATE,$2) RETURNING id::text`, seg, user).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO segment_efforts(segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s,sport_type,sub_type,superseded_at)
 SELECT $1,$2,$3,$4,now()+i*interval '1 minute',t,'cycling','generic',CASE WHEN i=1 THEN now() END FROM (VALUES(1,30),(2,120),(3,60)) efforts(i,t)`, seg, version, id, user); err != nil {
		t.Fatal(err)
	}
	before, err := LegacyRuleEfforts(ctx, tx, user, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	active, err := getRuleSegmentEfforts(ctx, tx, user, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	after := active[id]
	if len(before[id]) != 3 || len(after) != 2 || before[id][1]["rank"] != 3 || after[0]["rank"] != 2 || after[1]["rank"] != 1 {
		t.Fatalf("unexpected rank projection %v -> %v", before, after)
	}
}

func TestPreviewTagRemovalsIncludesCustomAndSystemTags(t *testing.T) {
	db, owner := chatPrefsTestDB(t)
	_, other := chatPrefsTestDB(t)
	db.ReadonlyPool = agentAuditReadonlyPool(t)
	ctx := context.Background()

	var actOwner, actOther string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,now(),'running') RETURNING id::text`, owner).Scan(&actOwner); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,now(),'running') RETURNING id::text`, other).Scan(&actOther); err != nil {
		t.Fatal(err)
	}
	var sysTag, customTag, otherTag string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO tags(user_id,name,color,is_system,system_code) VALUES($1,'Frost','#38BDF8',true,'frost') RETURNING id::text`, owner).Scan(&sysTag); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO tags(user_id,name,color,is_system) VALUES($1,'CustomRuleTag','#10B981',false) RETURNING id::text`, owner).Scan(&customTag); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO tags(user_id,name,color,is_system) VALUES($1,'OtherTag','#10B981',false) RETURNING id::text`, other).Scan(&otherTag); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{actOwner, sysTag}, {actOwner, customTag}, {actOther, otherTag}} {
		if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES($1,$2)`, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}

	var got map[string][]string
	if err := db.RulePreviewTx(ctx, owner, func(tx pgx.Tx) error {
		var err error
		got, err = db.PreviewTagRemovals(ctx, tx, owner, []string{actOwner, actOther})
		return err
	}); err != nil {
		t.Fatalf("RulePreviewTx: %v", err)
	}
	if !slices.Contains(got[actOwner], sysTag) || !slices.Contains(got[actOwner], customTag) || len(got[actOwner]) != 2 {
		t.Fatalf("got[actOwner] = %v, want [%s %s]", got[actOwner], sysTag, customTag)
	}
	if len(got[actOther]) != 0 {
		t.Fatalf("foreign removals leaked: %v", got[actOther])
	}
}
