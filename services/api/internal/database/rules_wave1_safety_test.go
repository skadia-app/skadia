package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func rulesSafetyTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
}

func rulesSafetyUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "rules-safety-"+userID[:8], "rules-safety-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `UPDATE tags SET is_system = false WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func rulesSafetyTag(t *testing.T, pool *pgxpool.Pool, userID, name string, isSystem bool) string {
	t.Helper()
	var systemCode *string
	if isSystem {
		known := map[string]string{
			"Pendeln":   "is_commute",
			"Indoor":    "is_indoor",
			"virtuell":  "is_virtual",
			"E-Bike":    "is_electric",
			"Frost":     "frost",
			"Rundtour":  "round_trip",
			"Gipfel":    "summit",
			"Lift":      "lift",
			"Wettkampf": "race",
			"manuell":   "manual_entry",
			"Regen":     "weather_rain",
		}
		if code, ok := known[name]; ok {
			systemCode = &code
		}
	}
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO tags (user_id, name, color, is_system, system_code) VALUES ($1, $2, '#111111', $3, $4) RETURNING id::text`,
		userID, name, isSystem, systemCode).Scan(&id); err != nil {
		t.Fatalf("insert tag %s: %v", name, err)
	}
	return id
}

func rulesSafetyGear(t *testing.T, pool *pgxpool.Pool, userID, name string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, $2, 'bike', 'bike') RETURNING id::text`,
		userID, name).Scan(&id); err != nil {
		t.Fatalf("insert gear %s: %v", name, err)
	}
	return id
}

func rulesSafetyActivity(t *testing.T, pool *pgxpool.Pool, userID string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO activities (id, user_id, sport_type, started_at, distance_m, title)
		 VALUES ($1, $2, 'cycling', NOW(), 10000, 'Original')`, id, userID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

func addTagAction(tagID string) string {
	return `[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]`
}

const rulesSafetyConditions = `[{"field":"distance_m","op":"gt","value":1000}]`

func TestCreateRuleRejectsForeignTagAndGearReferences(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	other := rulesSafetyUser(t, pool)
	foreignTag := rulesSafetyTag(t, pool, other, "Foreign", false)
	foreignGear := rulesSafetyGear(t, pool, other, "Foreign Bike")
	ownTag := rulesSafetyTag(t, pool, owner, "Own", false)

	for name, actions := range map[string]string{
		"foreign tag":           addTagAction(foreignTag),
		"foreign gear":          `[{"action":"set_gear","params":{"gear_id":"` + foreignGear + `"}}]`,
		"missing tag":           addTagAction(uuid.NewString()),
		"own and foreign mixed": `[{"action":"add_tag","params":{"tag_id":"` + ownTag + `"}},{"action":"remove_tag","params":{"tag_id":"` + foreignTag + `"}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
				Name: name, Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(actions),
			})
			if !errors.Is(err, ErrInvalidRuleReference) {
				t.Fatalf("CreateRule error = %v, want ErrInvalidRuleReference", err)
			}
		})
	}

	// Foreign tag hidden in a branch is rejected as well.
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":` + addTagAction(foreignTag) + `}]`
	if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "branch", Branches: json.RawMessage(branches),
	}); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("CreateRule branches error = %v, want ErrInvalidRuleReference", err)
	}

	// Own tag referenced twice in different case is accepted.
	upper := strings.ToUpper(ownTag)
	actions := `[{"action":"add_tag","params":{"tag_id":"` + ownTag + `"}},{"action":"remove_tag","params":{"tag_id":"` + upper + `"}}]`
	if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "own", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(actions),
	}); err != nil {
		t.Fatalf("CreateRule own tag: %v", err)
	}

	// Updating actions to a foreign tag is rejected.
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "update", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(addTagAction(ownTag)),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	foreignActions := json.RawMessage(addTagAction(foreignTag))
	if _, err := db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Actions: &foreignActions}); !errors.Is(err, ErrInvalidRuleReference) {
		t.Fatalf("UpdateRule error = %v, want ErrInvalidRuleReference", err)
	}
}

func TestUpdateRuleDeactivatesLegacyRuleWithStaleReferenceAndEmptyNumber(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	var ruleID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO automation_rules (user_id, name, conditions, conditions_logic, actions)
		VALUES ($1, 'Legacy', '[{"field":"distance_m","op":"gt","value":""}]'::jsonb, 'and', $2::jsonb)
		RETURNING id::text`, owner, addTagAction(uuid.NewString())).Scan(&ruleID); err != nil {
		t.Fatalf("insert legacy rule: %v", err)
	}
	inactive := false
	rule, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{IsActive: &inactive})
	if err != nil {
		t.Fatalf("UpdateRule is_active=false: %v", err)
	}
	if rule == nil || rule.IsActive {
		t.Fatalf("rule = %+v, want inactive", rule)
	}

	// Submitting the broken condition again is rejected.
	conditions := json.RawMessage(`[{"field":"distance_m","op":"gt","value":""}]`)
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Conditions: &conditions}); !errors.Is(err, rules.ErrInvalidConditionValue) {
		t.Fatalf("UpdateRule empty number error = %v, want ErrInvalidConditionValue", err)
	}
}

func TestActiveWebhookRuleCapOnCreateAndActivate(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	webhook := json.RawMessage(`[{"action":"webhook","params":{"url":"https://hooks.example.com/x"}}]`)
	for i := range rules.MaxActiveWebhookRulesPerUser {
		if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
			Name: fmt.Sprintf("hook-%d", i), Conditions: json.RawMessage(rulesSafetyConditions), Actions: webhook,
		}); err != nil {
			t.Fatalf("CreateRule %d: %v", i, err)
		}
	}
	if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "hook-over", Conditions: json.RawMessage(rulesSafetyConditions), Actions: webhook,
	}); !errors.Is(err, rules.ErrWebhookLimitExceeded) {
		t.Fatalf("CreateRule over cap error = %v, want ErrWebhookLimitExceeded", err)
	}

	// A webhook in a branch counts too: an inactive branch-webhook rule
	// cannot be activated while the cap is reached.
	inactive := false
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":` + string(webhook) + `}]`
	created, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "hook-inactive", IsActive: &inactive, Conditions: json.RawMessage("[]"), Actions: json.RawMessage("[]"), Branches: json.RawMessage(branches),
	})
	if err != nil || created.IsActive {
		t.Fatalf("create inactive webhook rule: %+v, %v", created, err)
	}
	active := true
	if _, err := db.UpdateRule(ctx, created.ID, owner, &model.AutomationRuleUpdate{IsActive: &active}); !errors.Is(err, rules.ErrWebhookLimitExceeded) {
		t.Fatalf("UpdateRule activate error = %v, want ErrWebhookLimitExceeded", err)
	}

	// Non-webhook rules are unaffected by the cap.
	if _, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "plain", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"private"}}]`),
	}); err != nil {
		t.Fatalf("CreateRule non-webhook: %v", err)
	}
}

func TestActiveWebhookRuleCapOnlyGuardsNewlyCountedRules(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	webhook := `[{"action":"webhook","params":{"url":"https://hooks.example.com/x"}}]`
	plain := `[{"action":"set_visibility","params":{"visibility":"private"}}]`

	insertRule := func(name string, active bool, actions string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO automation_rules (user_id, name, is_active, conditions, conditions_logic, actions)
			VALUES ($1, $2, $3, $4::jsonb, 'and', $5::jsonb)
			RETURNING id::text`, owner, name, active, rulesSafetyConditions, actions).Scan(&id); err != nil {
			t.Fatalf("insert rule %s: %v", name, err)
		}
		return id
	}

	// A user already over the cap (e.g. rules created before the cap existed).
	var overCapIDs []string
	for i := range rules.MaxActiveWebhookRulesPerUser + 2 {
		overCapIDs = append(overCapIDs, insertRule(fmt.Sprintf("legacy-hook-%d", i), true, webhook))
	}
	plainActive := insertRule("plain-active", true, plain)
	inactiveHook := insertRule("hook-inactive", false, webhook)

	// Editing an already-counted active webhook rule stays possible.
	name := "renamed hook"
	if _, err := db.UpdateRule(ctx, overCapIDs[0], owner, &model.AutomationRuleUpdate{Name: &name}); err != nil {
		t.Fatalf("rename over-cap webhook rule: %v", err)
	}
	newWebhook := json.RawMessage(`[{"action":"webhook","params":{"url":"https://hooks.example.com/y"}}]`)
	if _, err := db.UpdateRule(ctx, overCapIDs[1], owner, &model.AutomationRuleUpdate{Actions: &newWebhook}); err != nil {
		t.Fatalf("edit webhook of counted rule: %v", err)
	}
	active := true
	if _, err := db.UpdateRule(ctx, overCapIDs[2], owner, &model.AutomationRuleUpdate{IsActive: &active}); err != nil {
		t.Fatalf("re-sending is_active=true on counted rule: %v", err)
	}
	// Renaming an active rule without webhooks is unaffected.
	if _, err := db.UpdateRule(ctx, plainActive, owner, &model.AutomationRuleUpdate{Name: &name}); err != nil {
		t.Fatalf("rename plain rule: %v", err)
	}

	// Adding a first webhook to an active rule is newly counted: rejected.
	addHook := json.RawMessage(webhook)
	if _, err := db.UpdateRule(ctx, plainActive, owner, &model.AutomationRuleUpdate{Actions: &addHook}); !errors.Is(err, rules.ErrWebhookLimitExceeded) {
		t.Fatalf("add webhook to active rule error = %v, want ErrWebhookLimitExceeded", err)
	}
	// Activating an inactive webhook rule is newly counted: rejected.
	if _, err := db.UpdateRule(ctx, inactiveHook, owner, &model.AutomationRuleUpdate{IsActive: &active}); !errors.Is(err, rules.ErrWebhookLimitExceeded) {
		t.Fatalf("activate webhook rule error = %v, want ErrWebhookLimitExceeded", err)
	}
	// Deactivating stays possible.
	inactive := false
	if _, err := db.UpdateRule(ctx, overCapIDs[3], owner, &model.AutomationRuleUpdate{IsActive: &inactive}); err != nil {
		t.Fatalf("deactivate over-cap webhook rule: %v", err)
	}
}

func TestCreateRuleRejectsInvalidActionParamsDirectly(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	owner := rulesSafetyUser(t, pool)
	for name, actions := range map[string]string{
		"allowlist":     `[{"action":"webhook","params":{"url":"https://hooks.example.com","allowlist":["10.0.0.1"]}}]`,
		"set_field str": `[{"action":"set_field","params":{"field":"hide_map","value":"true"}}]`,
		"set_field col": `[{"action":"set_field","params":{"field":"title","value":true}}]`,
		"four webhooks": `[{"action":"webhook","params":{"url":"https://a.example.com"}},{"action":"webhook","params":{"url":"https://a.example.com"}},{"action":"webhook","params":{"url":"https://a.example.com"}},{"action":"webhook","params":{"url":"https://a.example.com"}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.CreateRule(context.Background(), owner, &model.AutomationRuleCreate{
				Name: name, Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(actions),
			})
			if !errors.Is(err, rules.ErrInvalidActionParams) && !errors.Is(err, rules.ErrWebhookLimitExceeded) {
				t.Fatalf("CreateRule error = %v, want action validation error", err)
			}
		})
	}
}

func TestRuleBranchesNullAndEmptyAreStoredAsSQLNull(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	tag := rulesSafetyTag(t, pool, owner, "Branchy", false)

	branchesIsNull := func(ruleID string) bool {
		t.Helper()
		var isNull bool
		if err := pool.QueryRow(ctx, `SELECT branches IS NULL FROM automation_rules WHERE id = $1`, ruleID).Scan(&isNull); err != nil {
			t.Fatalf("read branches: %v", err)
		}
		return isNull
	}

	created, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "null branches", Conditions: json.RawMessage(rulesSafetyConditions), Actions: json.RawMessage(addTagAction(tag)),
		Branches: json.RawMessage(`null`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if !branchesIsNull(created.ID) {
		t.Fatal("CreateRule with branches null stored a JSONB value, want SQL NULL")
	}

	for _, clear := range []string{`null`, `[]`, ` [] `, `[ ]`} {
		t.Run(clear, func(t *testing.T) {
			branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":` + addTagAction(tag) + `}]`
			rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
				Name: "with branches " + clear, Conditions: json.RawMessage(`[]`), Actions: json.RawMessage(`[]`),
				Branches: json.RawMessage(branches),
			})
			if err != nil {
				t.Fatalf("CreateRule with branches: %v", err)
			}
			// Omitting branches keeps them.
			name := "renamed " + clear
			updated, err := db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Name: &name})
			if err != nil {
				t.Fatalf("UpdateRule rename: %v", err)
			}
			if !updated.HasBranches() {
				t.Fatal("omitting branches cleared them")
			}
			if _, err = db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Branches: json.RawMessage(clear)}); err == nil {
				t.Fatal("cleared branches without usable fallback")
			}
			conditions, actions := json.RawMessage(rulesSafetyConditions), json.RawMessage(addTagAction(tag))
			updated, err = db.UpdateRule(ctx, rule.ID, owner, &model.AutomationRuleUpdate{Branches: json.RawMessage(clear), Conditions: &conditions, Actions: &actions})
			if err != nil {
				t.Fatalf("UpdateRule clear branches: %v", err)
			}
			if updated.HasBranches() || !branchesIsNull(rule.ID) {
				t.Fatalf("branches not cleared: %s", updated.Branches)
			}
		})
	}
}

func insertSystemRule(t *testing.T, pool *pgxpool.Pool, userID, systemType, actions string, branches *string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO automation_rules (user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, branches)
		VALUES ($1, $2, true, $2, true, -98, $3::jsonb, 'and', $4::jsonb, $5::jsonb)
		RETURNING id::text`, userID, systemType, rulesSafetyConditions, actions, branches).Scan(&id); err != nil {
		t.Fatalf("insert system rule %s: %v", systemType, err)
	}
	return id
}

func TestUpdateSystemRuleKeepsActionsImmutable(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	frostTag := rulesSafetyTag(t, pool, owner, "Frost", true)
	otherTag := rulesSafetyTag(t, pool, owner, "Other", false)
	ruleID := insertSystemRule(t, pool, owner, "frost", addTagAction(frostTag), nil)

	// Identical actions (different whitespace/key order), branches null,
	// changed conditions and activation: exactly what the editor sends.
	same := json.RawMessage(`[ { "params" : { "tag_id" : "` + frostTag + `" }, "action" : "add_tag" } ]`)
	conditions := json.RawMessage(`[{"field":"min_temperature_c","op":"lte","value":-2}]`)
	inactive := false
	trigger := "on_import"
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{
		Actions: &same, Branches: json.RawMessage(`null`), Conditions: &conditions, IsActive: &inactive, TriggerEvent: &trigger,
	}); err != nil {
		t.Fatalf("UpdateRule unchanged actions: %v", err)
	}

	changed := json.RawMessage(addTagAction(otherTag))
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Actions: &changed}); !errors.Is(err, ErrSystemRuleActionsImmutable) {
		t.Fatalf("UpdateRule changed actions error = %v, want ErrSystemRuleActionsImmutable", err)
	}
	branches := json.RawMessage(`[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":` + addTagAction(frostTag) + `}]`)
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Branches: branches}); !errors.Is(err, ErrSystemRuleActionsImmutable) {
		t.Fatalf("UpdateRule add branches error = %v, want ErrSystemRuleActionsImmutable", err)
	}
}

func TestUpdateCommuteSystemRuleAllowsOnlyCommuteActions(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	pendelTag := rulesSafetyTag(t, pool, owner, "Pendeln", true)
	otherTag := rulesSafetyTag(t, pool, owner, "Other", false)
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":` + addTagAction(pendelTag) + `}]`
	ruleID := insertSystemRule(t, pool, owner, "commute_auto", `[]`, &branches)

	actions := json.RawMessage(addTagAction(pendelTag))
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{
		Actions: &actions, Branches: json.RawMessage(branches),
	}); err != nil {
		t.Fatalf("UpdateRule commute UI save: %v", err)
	}
	withFlag := json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + pendelTag + `"}},{"action":"set_commute","params":{"commute":true}}]`)
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Actions: &withFlag, Branches: json.RawMessage(`null`)}); err != nil {
		t.Fatalf("UpdateRule commute single route: %v", err)
	}

	foreign := json.RawMessage(addTagAction(otherTag))
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Actions: &foreign}); !errors.Is(err, ErrSystemRuleActionsImmutable) {
		t.Fatalf("UpdateRule foreign add_tag error = %v, want ErrSystemRuleActionsImmutable", err)
	}
	badBranches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + rulesSafetyConditions + `}],"actions":[{"action":"webhook","params":{"url":"https://hooks.example.com"}}]}]`
	if _, err := db.UpdateRule(ctx, ruleID, owner, &model.AutomationRuleUpdate{Branches: json.RawMessage(badBranches)}); !errors.Is(err, ErrSystemRuleActionsImmutable) {
		t.Fatalf("UpdateRule webhook branch error = %v, want ErrSystemRuleActionsImmutable", err)
	}
}

func TestJSONActionsEqualAndBranchesEmpty(t *testing.T) {
	if !jsonActionsEqual(json.RawMessage(`[{"a":1,"b":[true]}]`), json.RawMessage(` [ {"b":[true], "a":1.0} ]`)) {
		t.Fatal("semantically equal actions reported different")
	}
	if !jsonActionsEqual(nil, json.RawMessage(`null`)) || !jsonActionsEqual(json.RawMessage(`[]`), nil) {
		t.Fatal("absent/null/[] actions must be equal")
	}
	if jsonActionsEqual(json.RawMessage(`[{"a":1}]`), json.RawMessage(`[{"a":2}]`)) {
		t.Fatal("different actions reported equal")
	}
	if jsonActionsEqual(json.RawMessage(`[`), json.RawMessage(`[`)) {
		t.Fatal("undecodable actions must not compare equal")
	}
	for _, raw := range []string{"", "null", " null ", "[]", " [] ", "[ ]", "[\n]"} {
		if !jsonBranchesEmpty(json.RawMessage(raw)) {
			t.Fatalf("jsonBranchesEmpty(%q) = false", raw)
		}
	}
	if jsonBranchesEmpty(json.RawMessage(`[{}]`)) {
		t.Fatal("jsonBranchesEmpty([{}]) = true")
	}
}

func TestApplyRuleChangeAddTagIgnoresForeignTag(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	attacker := rulesSafetyUser(t, pool)
	victim := rulesSafetyUser(t, pool)
	victimTag := rulesSafetyTag(t, pool, victim, "Secret", false)
	victimActivity := rulesSafetyActivity(t, pool, victim)
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, victimActivity, victimTag); err != nil {
		t.Fatalf("victim junction: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE tags SET activity_count = 1 WHERE id = $1`, victimTag); err != nil {
		t.Fatalf("victim count: %v", err)
	}
	attackerActivity := rulesSafetyActivity(t, pool, attacker)

	if _, err := db.ApplyRuleChange(ctx, attacker, attackerActivity, "add_tag", victimTag); err != nil {
		t.Fatalf("ApplyRuleChange add_tag: %v", err)
	}
	var tags []string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`, attackerActivity).Scan(&tags); err != nil {
		t.Fatalf("read attacker activity: %v", err)
	}
	if len(tags) != 0 {
		t.Fatalf("attacker activity tags = %v, want none (foreign tag name leaked)", tags)
	}
	var junctions, count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activity_tags WHERE activity_id = $1`, attackerActivity).Scan(&junctions); err != nil {
		t.Fatalf("count junctions: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, victimTag).Scan(&count); err != nil {
		t.Fatalf("read victim count: %v", err)
	}
	if junctions != 0 || count != 1 {
		t.Fatalf("junctions = %d, victim activity_count = %d; want 0 and 1", junctions, count)
	}

	// Writing to a foreign activity through any field is a no-op.
	if _, err := db.ApplyRuleChange(ctx, attacker, victimActivity, "remove_tag", victimTag); err != nil {
		t.Fatalf("ApplyRuleChange remove_tag foreign: %v", err)
	}
	if _, err := db.ApplyRuleChange(ctx, attacker, victimActivity, "hide_map", true); err != nil {
		t.Fatalf("ApplyRuleChange hide_map foreign: %v", err)
	}
	var hideMap bool
	if err := pool.QueryRow(ctx, `SELECT COUNT(*), bool_or(a.hide_map) FROM activity_tags at JOIN activities a ON a.id = at.activity_id WHERE at.activity_id = $1`, victimActivity).Scan(&junctions, &hideMap); err != nil {
		t.Fatalf("read victim activity: %v", err)
	}
	if junctions != 1 || hideMap {
		t.Fatalf("victim junctions = %d, hide_map = %v; want 1 and false", junctions, hideMap)
	}
}

func TestApplyRuleChangeAddAndRemoveOwnTag(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	tag := rulesSafetyTag(t, pool, owner, "Gravel", false)
	activity := rulesSafetyActivity(t, pool, owner)

	if _, err := db.ApplyRuleChange(ctx, owner, activity, "add_tag", tag); err != nil {
		t.Fatalf("add_tag: %v", err)
	}
	var tags []string
	var count int
	if err := pool.QueryRow(ctx, `SELECT a.tags, t.activity_count FROM activities a, tags t WHERE a.id = $1 AND t.id = $2`, activity, tag).Scan(&tags, &count); err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(tags) != 1 || tags[0] != "Gravel" || count != 1 {
		t.Fatalf("tags = %v, count = %d; want [Gravel] and 1", tags, count)
	}
	if _, err := db.ApplyRuleChange(ctx, owner, activity, "remove_tag", tag); err != nil {
		t.Fatalf("remove_tag: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(a.tags, '{}'), t.activity_count FROM activities a, tags t WHERE a.id = $1 AND t.id = $2`, activity, tag).Scan(&tags, &count); err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(tags) != 0 || count != 0 {
		t.Fatalf("after remove tags = %v, count = %d; want [] and 0", tags, count)
	}
}

func TestApplyRuleChangeRetractOnlyRemovesAutomaticProvenance(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	tag := rulesSafetyTag(t, pool, owner, "Rundtour", true)

	for _, provenance := range []string{"rule", "system", "enrichment", "manual"} {
		t.Run(provenance, func(t *testing.T) {
			activity := rulesSafetyActivity(t, pool, owner)
			if _, err := pool.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, $3)`, activity, tag, provenance); err != nil {
				t.Fatalf("insert junction: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE activities SET tags = ARRAY['Rundtour'] WHERE id = $1`, activity); err != nil {
				t.Fatalf("set tag cache: %v", err)
			}
			if _, err := db.ApplyRuleChange(ctx, owner, activity, "remove_tag_retract", tag); err != nil {
				t.Fatalf("remove_tag_retract: %v", err)
			}
			var junctions int
			var tags []string
			if err := pool.QueryRow(ctx, `
				SELECT (SELECT COUNT(*) FROM activity_tags WHERE activity_id = $1 AND tag_id = $2), COALESCE(a.tags, '{}')
				FROM activities a WHERE a.id = $1`, activity, tag).Scan(&junctions, &tags); err != nil {
				t.Fatalf("read: %v", err)
			}
			wantKept := provenance == "manual"
			if (junctions == 1) != wantKept || (len(tags) == 1) != wantKept {
				t.Fatalf("junctions = %d, tags = %v; want kept = %v", junctions, tags, wantKept)
			}
		})
	}
}

func TestApplyRuleChangeBoolFieldsRequireStrictBool(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	activity := rulesSafetyActivity(t, pool, owner)
	for _, value := range []any{"true", 1, nil} {
		if _, err := db.ApplyRuleChange(ctx, owner, activity, "is_round_trip", value); err == nil {
			t.Fatalf("ApplyRuleChange is_round_trip %#v: want error", value)
		}
	}
	if _, err := db.ApplyRuleChange(ctx, owner, activity, "is_round_trip", true); err != nil {
		t.Fatalf("ApplyRuleChange is_round_trip true: %v", err)
	}
	var roundTrip bool
	if err := pool.QueryRow(ctx, `SELECT is_round_trip FROM activities WHERE id = $1`, activity).Scan(&roundTrip); err != nil {
		t.Fatalf("read: %v", err)
	}
	if !roundTrip {
		t.Fatal("is_round_trip = false, want true")
	}
}

func TestValidateRuleGearAssignmentSameReasonForForeignAndMissingGear(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	other := rulesSafetyUser(t, pool)
	activity := rulesSafetyActivity(t, pool, owner)
	foreignGear := rulesSafetyGear(t, pool, other, "Foreign")

	validForeign, reasonForeign, err := db.ValidateRuleGearAssignment(ctx, activity, owner, foreignGear)
	if err != nil {
		t.Fatalf("foreign: %v", err)
	}
	validMissing, reasonMissing, err := db.ValidateRuleGearAssignment(ctx, activity, owner, uuid.NewString())
	if err != nil {
		t.Fatalf("missing: %v", err)
	}
	if validForeign || validMissing || reasonForeign != reasonMissing {
		t.Fatalf("foreign = (%v, %q), missing = (%v, %q); want identical rejection", validForeign, reasonForeign, validMissing, reasonMissing)
	}
}

func TestApplyRuleChangeSetGearRespectsManualAssignmentAndRefreshesStats(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	oldGear := rulesSafetyGear(t, pool, owner, "Old Bike")
	newGear := rulesSafetyGear(t, pool, owner, "New Bike")
	manualGear := rulesSafetyGear(t, pool, owner, "Manual Bike")

	primary := func(activityID string) (string, string) {
		t.Helper()
		var gearID, source string
		if err := pool.QueryRow(ctx, `SELECT gear_id::text, source FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`, activityID).Scan(&gearID, &source); err != nil {
			t.Fatalf("read primary: %v", err)
		}
		return gearID, source
	}
	totalActivities := func(gearID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, gearID).Scan(&n); err != nil {
			t.Fatalf("read gear totals: %v", err)
		}
		return n
	}

	// Rule-sourced assignment is replaced and both gears' totals refresh.
	ruleActivity := rulesSafetyActivity(t, pool, owner)
	if err := SetPrimaryGearForActivityTx(ctx, pool, ruleActivity, oldGear, "rule"); err != nil {
		t.Fatalf("seed rule assignment: %v", err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, oldGear); err != nil {
		t.Fatalf("seed refresh: %v", err)
	}
	if got := totalActivities(oldGear); got != 1 {
		t.Fatalf("old gear total_activities = %d before, want 1", got)
	}
	if _, err := db.ApplyRuleChange(ctx, owner, ruleActivity, "gear_id", newGear); err != nil {
		t.Fatalf("ApplyRuleChange gear_id: %v", err)
	}
	if gearID, source := primary(ruleActivity); gearID != newGear || source != "rule" {
		t.Fatalf("primary = %s/%s, want %s/rule", gearID, source, newGear)
	}
	if got := totalActivities(newGear); got != 1 {
		t.Fatalf("new gear total_activities = %d, want 1", got)
	}
	if got := totalActivities(oldGear); got != 0 {
		t.Fatalf("old gear total_activities = %d, want 0", got)
	}

	// Manual assignment is never overwritten nor cleared.
	manualActivity := rulesSafetyActivity(t, pool, owner)
	if err := SetPrimaryGearForActivityTx(ctx, pool, manualActivity, manualGear, "user"); err != nil {
		t.Fatalf("seed manual assignment: %v", err)
	}
	if _, err := db.ApplyRuleChange(ctx, owner, manualActivity, "gear_id", newGear); err != nil {
		t.Fatalf("ApplyRuleChange gear_id manual: %v", err)
	}
	if gearID, source := primary(manualActivity); gearID != manualGear || source != "user" {
		t.Fatalf("manual primary = %s/%s, want %s/user", gearID, source, manualGear)
	}
	if _, err := db.ApplyRuleChange(ctx, owner, manualActivity, "gear_id", ""); err != nil {
		t.Fatalf("ApplyRuleChange clear manual: %v", err)
	}
	if gearID, _ := primary(manualActivity); gearID != manualGear {
		t.Fatalf("manual primary cleared to %s", gearID)
	}
}

func TestApplyRuleChangeSetGearRespectsFusionAssignment(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	fusionGear := rulesSafetyGear(t, pool, owner, "Fusion Bike")
	ruleGear := rulesSafetyGear(t, pool, owner, "Rule Bike")
	manualGear := rulesSafetyGear(t, pool, owner, "Manual Bike")

	primary := func(activityID string) (string, string) {
		t.Helper()
		var gearID, source string
		if err := pool.QueryRow(ctx, `SELECT gear_id::text, source FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`, activityID).Scan(&gearID, &source); err != nil {
			t.Fatalf("read primary: %v", err)
		}
		return gearID, source
	}
	totalActivities := func(gearID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, gearID).Scan(&n); err != nil {
			t.Fatalf("read gear totals: %v", err)
		}
		return n
	}

	fusionActivity := rulesSafetyActivity(t, pool, owner)
	if err := SetPrimaryGearForActivityTx(ctx, pool, fusionActivity, fusionGear, "fusion"); err != nil {
		t.Fatalf("seed fusion assignment: %v", err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, fusionGear); err != nil {
		t.Fatalf("seed refresh: %v", err)
	}
	if got := totalActivities(fusionGear); got != 1 {
		t.Fatalf("fusion gear total_activities = %d before, want 1", got)
	}

	// Direct respecting-user helpers must preserve source='fusion'.
	changed, oldID, err := SetPrimaryGearForActivityRespectingUserTx(ctx, pool, fusionActivity, owner, ruleGear, "rule")
	if err != nil {
		t.Fatalf("SetPrimaryGearForActivityRespectingUserTx: %v", err)
	}
	if changed || oldID != fusionGear {
		t.Fatalf("SetPrimaryGearForActivityRespectingUserTx = (%v, %s), want (false, %s)", changed, oldID, fusionGear)
	}
	changed, oldID, err = ClearPrimaryGearForActivityRespectingUserTx(ctx, pool, fusionActivity, owner)
	if err != nil {
		t.Fatalf("ClearPrimaryGearForActivityRespectingUserTx: %v", err)
	}
	if changed || oldID != "" {
		t.Fatalf("ClearPrimaryGearForActivityRespectingUserTx = (%v, %q), want (false, \"\")", changed, oldID)
	}

	// ApplyRuleChange set/clear must leave fusion gear and totals untouched.
	changed, err = db.ApplyRuleChange(ctx, owner, fusionActivity, "gear_id", ruleGear)
	if err != nil {
		t.Fatalf("ApplyRuleChange gear_id fusion: %v", err)
	}
	if changed {
		t.Fatalf("ApplyRuleChange gear_id fusion changed=true, want false")
	}
	if gearID, source := primary(fusionActivity); gearID != fusionGear || source != "fusion" {
		t.Fatalf("fusion primary after set = %s/%s, want %s/fusion", gearID, source, fusionGear)
	}
	if got := totalActivities(fusionGear); got != 1 {
		t.Fatalf("fusion gear total_activities = %d, want 1", got)
	}
	if got := totalActivities(ruleGear); got != 0 {
		t.Fatalf("rule gear total_activities = %d, want 0", got)
	}

	changed, err = db.ApplyRuleChange(ctx, owner, fusionActivity, "gear_id", "")
	if err != nil {
		t.Fatalf("ApplyRuleChange clear fusion: %v", err)
	}
	if changed {
		t.Fatalf("ApplyRuleChange clear fusion changed=true, want false")
	}
	if gearID, source := primary(fusionActivity); gearID != fusionGear || source != "fusion" {
		t.Fatalf("fusion primary after clear = %s/%s, want %s/fusion", gearID, source, fusionGear)
	}

	// Import gear handoff and deferred import rule writes must also preserve
	// source='fusion' and leave totals intact once finalized.
	if _, err := db.BeginRuleGearImport(ctx, owner, fusionActivity, RecordedGear{Items: []string{ruleGear}}); err != nil {
		t.Fatalf("BeginRuleGearImport fusion: %v", err)
	}
	changed, err = db.ApplyImportGearChange(ctx, owner, fusionActivity, ruleGear)
	if err != nil {
		t.Fatalf("ApplyImportGearChange set fusion: %v", err)
	}
	if changed {
		t.Fatalf("ApplyImportGearChange set fusion changed=true, want false")
	}
	changed, err = db.ApplyImportGearChange(ctx, owner, fusionActivity, "")
	if err != nil {
		t.Fatalf("ApplyImportGearChange clear fusion: %v", err)
	}
	if changed {
		t.Fatalf("ApplyImportGearChange clear fusion changed=true, want false")
	}
	if err := db.FinishRuleGearImport(ctx, owner, fusionActivity, false); err != nil {
		t.Fatalf("FinishRuleGearImport fusion: %v", err)
	}
	if gearID, source := primary(fusionActivity); gearID != fusionGear || source != "fusion" {
		t.Fatalf("fusion primary after import lifecycle = %s/%s, want %s/fusion", gearID, source, fusionGear)
	}
	if got := totalActivities(fusionGear); got != 1 {
		t.Fatalf("fusion gear total_activities after import lifecycle = %d, want 1", got)
	}
	if got := totalActivities(ruleGear); got != 0 {
		t.Fatalf("rule gear total_activities after import lifecycle = %d, want 0", got)
	}

	primaryCount := func(activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`, activityID).Scan(&n); err != nil {
			t.Fatalf("count primary: %v", err)
		}
		return n
	}

	// Non-protected sources ('rule', 'import', 'legacy') remain directly
	// overwritable and directly clearable by rules.
	for _, src := range []string{"rule", "import", "legacy"} {
		act := rulesSafetyActivity(t, pool, owner)
		if err := SetPrimaryGearForActivityTx(ctx, pool, act, fusionGear, src); err != nil {
			t.Fatalf("seed %s assignment: %v", src, err)
		}
		changed, err = db.ApplyRuleChange(ctx, owner, act, "gear_id", ruleGear)
		if err != nil {
			t.Fatalf("ApplyRuleChange gear_id %s: %v", src, err)
		}
		if !changed {
			t.Fatalf("ApplyRuleChange gear_id %s changed=false, want true", src)
		}
		if gearID, source := primary(act); gearID != ruleGear || source != "rule" {
			t.Fatalf("%s primary after rule = %s/%s, want %s/rule", src, gearID, source, ruleGear)
		}
		// Re-seed with the original non-protected source so clear exercises
		// ClearPrimaryGearForActivityRespectingUserTx directly against src.
		if err := SetPrimaryGearForActivityTx(ctx, pool, act, fusionGear, src); err != nil {
			t.Fatalf("re-seed %s assignment before clear: %v", src, err)
		}
		changed, err = db.ApplyRuleChange(ctx, owner, act, "gear_id", "")
		if err != nil {
			t.Fatalf("ApplyRuleChange clear %s: %v", src, err)
		}
		if !changed {
			t.Fatalf("ApplyRuleChange clear %s changed=false, want true", src)
		}
		if got := primaryCount(act); got != 0 {
			t.Fatalf("%s primary count after clear = %d, want 0", src, got)
		}
	}

	// Explicit user edits (AssignManualActivityGear and UpdateActivity PATCH set/clear)
	// still override and clear source='fusion' and refresh totals.
	if err := db.AssignManualActivityGear(ctx, owner, fusionActivity, manualGear); err != nil {
		t.Fatalf("AssignManualActivityGear over fusion: %v", err)
	}
	if gearID, source := primary(fusionActivity); gearID != manualGear || source != "user" {
		t.Fatalf("fusion primary after manual override = %s/%s, want %s/user", gearID, source, manualGear)
	}
	if got := totalActivities(fusionGear); got != 0 {
		t.Fatalf("fusion gear total_activities after manual override = %d, want 0", got)
	}
	if got := totalActivities(manualGear); got != 1 {
		t.Fatalf("manual gear total_activities after manual override = %d, want 1", got)
	}

	patchActivity := rulesSafetyActivity(t, pool, owner)
	if err := SetPrimaryGearForActivityTx(ctx, pool, patchActivity, fusionGear, "fusion"); err != nil {
		t.Fatalf("seed patch fusion assignment: %v", err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, fusionGear); err != nil {
		t.Fatalf("seed patch refresh: %v", err)
	}
	if _, err := db.UpdateActivity(ctx, patchActivity, owner, &model.ActivityUpdate{
		GearID: json.RawMessage(`"` + manualGear + `"`),
	}); err != nil {
		t.Fatalf("UpdateActivity set gear over fusion: %v", err)
	}
	if gearID, source := primary(patchActivity); gearID != manualGear || source != "user" {
		t.Fatalf("patchActivity primary after set = %s/%s, want %s/user", gearID, source, manualGear)
	}
	if got := totalActivities(fusionGear); got != 0 {
		t.Fatalf("fusion gear total_activities after PATCH set = %d, want 0", got)
	}
	if got := totalActivities(manualGear); got != 2 {
		t.Fatalf("manual gear total_activities after PATCH set = %d, want 2", got)
	}

	// Re-seed source='fusion' and verify PATCH clear with both null and "".
	for _, clearRaw := range []json.RawMessage{json.RawMessage("null"), json.RawMessage(`""`)} {
		if err := SetPrimaryGearForActivityTx(ctx, pool, patchActivity, fusionGear, "fusion"); err != nil {
			t.Fatalf("re-seed fusion for clear %s: %v", clearRaw, err)
		}
		if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, fusionGear); err != nil {
			t.Fatalf("refresh fusion before clear %s: %v", clearRaw, err)
		}
		if _, err := db.UpdateActivity(ctx, patchActivity, owner, &model.ActivityUpdate{GearID: clearRaw}); err != nil {
			t.Fatalf("UpdateActivity clear gear %s over fusion: %v", clearRaw, err)
		}
		if got := primaryCount(patchActivity); got != 0 {
			t.Fatalf("patchActivity primary count after clear %s = %d, want 0", clearRaw, got)
		}
		if got := totalActivities(fusionGear); got != 0 {
			t.Fatalf("fusion gear total_activities after clear %s = %d, want 0", clearRaw, got)
		}
	}
}

func TestApplyRuleChangeNameTemplateRespectsManualTitle(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)
	auto := rulesSafetyActivity(t, pool, owner)
	manual := rulesSafetyActivity(t, pool, owner)
	if _, err := pool.Exec(ctx, `UPDATE activities SET title = 'Mine', title_is_manual = true WHERE id = $1`, manual); err != nil {
		t.Fatalf("mark manual: %v", err)
	}
	for _, id := range []string{auto, manual} {
		if _, err := db.ApplyRuleChange(ctx, owner, id, "set_name_template", "Rule Title"); err != nil {
			t.Fatalf("set_name_template: %v", err)
		}
	}
	read := func(id string) (string, bool) {
		var title string
		var isManual bool
		if err := pool.QueryRow(ctx, `SELECT title, COALESCE(title_is_manual, false) FROM activities WHERE id = $1`, id).Scan(&title, &isManual); err != nil {
			t.Fatalf("read title: %v", err)
		}
		return title, isManual
	}
	if title, isManual := read(auto); title != "Rule Title" || isManual {
		t.Fatalf("auto activity = %q manual=%v, want Rule Title manual=false", title, isManual)
	}
	if title, isManual := read(manual); title != "Mine" || !isManual {
		t.Fatalf("manual activity = %q manual=%v, want Mine manual=true", title, isManual)
	}
}

func TestApplyRuleChangeTagModifierEligibilityAndSafeRemovalOverride(t *testing.T) {
	pool := rulesSafetyTestPool(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	owner := rulesSafetyUser(t, pool)

	ebikeID, _, err := EnsureSystemTagTx(ctx, pool, owner, "is_electric", "E-Bike", "#16A34A", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_electric: %v", err)
	}
	virtualID, _, err := EnsureSystemTagTx(ctx, pool, owner, "is_virtual", "virtuell", "#8B5CF6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_virtual: %v", err)
	}
	customID := rulesSafetyTag(t, pool, owner, "RuleCustom", false)

	// 1. Running activity: add_tag(is_electric) must be rejected BEFORE mutating
	//    activity_tags or clearing activity_tag_removals (even with OverrideTagRemovals=true).
	runAct := rulesSafetyActivity(t, pool, owner)
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'running' WHERE id = $1`, runAct); err != nil {
		t.Fatalf("set running: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`, runAct, ebikeID); err != nil {
		t.Fatalf("seed ebike removal: %v", err)
	}
	mutated, err := db.ApplyRuleChangeWithOptions(ctx, owner, runAct, "add_tag", ebikeID, RuleChangeOptions{OverrideTagRemovals: true})
	if err != nil {
		t.Fatalf("ApplyRuleChangeWithOptions(is_electric on running): %v", err)
	}
	if mutated {
		t.Fatal("add_tag(is_electric) on running returned mutated=true, want false")
	}
	var ebikeLinked, ebikeRemovalExists, isElectric bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2),
		       COALESCE(is_electric, false)
		FROM activities WHERE id = $1
	`, runAct, ebikeID).Scan(&ebikeLinked, &ebikeRemovalExists, &isElectric); err != nil {
		t.Fatal(err)
	}
	if ebikeLinked || !ebikeRemovalExists || isElectric {
		t.Fatalf("running after rejected is_electric override: linked=%v removal=%v is_electric=%v, want false/true/false",
			ebikeLinked, ebikeRemovalExists, isElectric)
	}

	// 2. Cycling activity: add_tag(is_electric) with override succeeds and clears removal.
	bikeAct := rulesSafetyActivity(t, pool, owner)
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'cycling' WHERE id = $1`, bikeAct); err != nil {
		t.Fatalf("set cycling: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`, bikeAct, ebikeID); err != nil {
		t.Fatalf("seed bike ebike removal: %v", err)
	}
	mutated, err = db.ApplyRuleChangeWithOptions(ctx, owner, bikeAct, "add_tag", ebikeID, RuleChangeOptions{OverrideTagRemovals: true})
	if err != nil || !mutated {
		t.Fatalf("ApplyRuleChangeWithOptions(is_electric on cycling) = (%v, %v), want (true, nil)", mutated, err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2),
		       COALESCE(is_electric, false)
		FROM activities WHERE id = $1
	`, bikeAct, ebikeID).Scan(&ebikeLinked, &ebikeRemovalExists, &isElectric); err != nil {
		t.Fatal(err)
	}
	if !ebikeLinked || ebikeRemovalExists || !isElectric {
		t.Fatalf("cycling after is_electric override: linked=%v removal=%v is_electric=%v, want true/false/true",
			ebikeLinked, ebikeRemovalExists, isElectric)
	}

	// 3. Virtual activity: remove_tag and remove_tag_retract on is_virtual must skip cleanly
	//    without raising the DB trigger exception.
	virtAct := rulesSafetyActivity(t, pool, owner)
	if _, err := pool.Exec(ctx, `UPDATE activities SET is_virtual = true WHERE id = $1`, virtAct); err != nil {
		t.Fatalf("set virtual: %v", err)
	}
	for _, field := range []string{"remove_tag", "remove_tag_retract"} {
		mutated, err := db.ApplyRuleChange(ctx, owner, virtAct, field, virtualID)
		if err != nil || mutated {
			t.Fatalf("ApplyRuleChange(%s, is_virtual on virtual) = (%v, %v), want (false, nil)", field, mutated, err)
		}
	}
	var virtLinked bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`, virtAct, virtualID).Scan(&virtLinked); err != nil {
		t.Fatal(err)
	}
	if !virtLinked {
		t.Fatal("is_virtual tag was unexpectedly removed from virtual activity")
	}

	// 4. Custom tag: no-op override (tag already assigned) must NOT consume/delete a
	//    stale activity_tag_removals row; valid override after removal clears it.
	if mutated, err := db.ApplyRuleChange(ctx, owner, runAct, "add_tag", customID); err != nil || !mutated {
		t.Fatalf("initial custom add_tag = (%v, %v), want (true, nil)", mutated, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`, runAct, customID); err != nil {
		t.Fatalf("seed stale custom removal: %v", err)
	}
	mutated, err = db.ApplyRuleChangeWithOptions(ctx, owner, runAct, "add_tag", customID, RuleChangeOptions{OverrideTagRemovals: true})
	if err != nil || mutated {
		t.Fatalf("no-op custom override = (%v, %v), want (false, nil)", mutated, err)
	}
	var customRemovalExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`, runAct, customID).Scan(&customRemovalExists); err != nil {
		t.Fatal(err)
	}
	if !customRemovalExists {
		t.Fatal("no-op add_tag with OverrideTagRemovals=true must not delete activity_tag_removals")
	}

	// Now remove the custom tag, verify non-override respects removal, then override restores & clears.
	if mutated, err := db.ApplyRuleChange(ctx, owner, runAct, "remove_tag", customID); err != nil || !mutated {
		t.Fatalf("remove custom tag = (%v, %v), want (true, nil)", mutated, err)
	}
	if mutated, err := db.ApplyRuleChange(ctx, owner, runAct, "add_tag", customID); err != nil || mutated {
		t.Fatalf("custom add_tag without override = (%v, %v), want (false, nil)", mutated, err)
	}
	if mutated, err := db.ApplyRuleChangeWithOptions(ctx, owner, runAct, "add_tag", customID, RuleChangeOptions{OverrideTagRemovals: true}); err != nil || !mutated {
		t.Fatalf("custom add_tag with override = (%v, %v), want (true, nil)", mutated, err)
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`, runAct, customID).Scan(&customRemovalExists); err != nil {
		t.Fatal(err)
	}
	if customRemovalExists {
		t.Fatal("valid custom add_tag override must clear activity_tag_removals")
	}
}
