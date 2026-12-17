package automation

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestApplyChangesSkipsWebhooksForBulkAndManualApply(t *testing.T) {
	var sent atomic.Int32
	d, _ := newTestDispatcher(t, 1, 8, 8, func(context.Context, string, []byte) error {
		sent.Add(1)
		return nil
	})
	previous := defaultWebhookDispatcher
	defaultWebhookDispatcher = d
	t.Cleanup(func() { defaultWebhookDispatcher = previous })

	rule := model.AutomationRule{ID: uuid.NewString(), Name: "hook"}
	actions := []rules.Action{{Action: "webhook", Params: json.RawMessage(`{"url":"https://hooks.example.com/x"}`)}}
	for _, trigger := range []string{"", "on_manual_apply"} {
		// db is never touched for webhook-only actions.
		if _, err := applyChanges(context.Background(), nil, uuid.NewString(), "user-a", rule, actions, nil, applyContext{trigger: trigger}); err != nil {
			t.Fatalf("applyChanges: %v", err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := sent.Load(); got != 0 {
		t.Fatalf("webhooks sent for bulk/manual apply = %d, want 0", got)
	}

	stats := &ruleStats{}
	ac := applyContext{trigger: "on_import", allowExternal: true, stats: stats}
	defaultWebhookDispatcher = &WebhookDispatcher{isClosed: func() bool { return true }}
	if _, err := applyChanges(context.Background(), nil, uuid.NewString(), "user-a", rule, actions, nil, ac); err != nil {
		t.Fatal(err)
	}
	if stats.applied != 0 || stats.warning != "webhook_not_queued" {
		t.Fatalf("rejected webhook: %+v", stats)
	}
	defaultWebhookDispatcher = d
	ac.stats = &ruleStats{}
	stats = ac.stats
	if _, err := applyChanges(context.Background(), nil, uuid.NewString(), "user-a", rule, actions, nil, ac); err != nil {
		t.Fatalf("applyChanges: %v", err)
	}
	if stats.applied != 1 || stats.warning != "" || !stats.checked["webhook_not_queued"] {
		t.Fatal("queued webhook did not count as an applied action")
	}
	waitFor(t, "webhook delivery on import", func() bool { return sent.Load() == 1 })

	// A correction must not send another webhook.
	if _, err := applyChanges(context.Background(), nil, uuid.NewString(), "user-a", rule, actions, nil,
		applyContext{trigger: "on_enrichment_complete"}); err != nil {
		t.Fatalf("applyChanges: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if sent.Load() != 1 {
		t.Fatal("webhook repeated on correction")
	}
}

func TestSystemRuleSpecByType(t *testing.T) {
	spec, ok := SystemRuleSpecByType("round_trip")
	if !ok || spec.TagName != "Rundtour" {
		t.Fatalf("round_trip spec = %+v, %v", spec, ok)
	}
	if _, ok := SystemRuleSpecByType("commute_auto"); ok {
		t.Fatal("on-demand commute_auto must not resolve to a canonical spec")
	}
	if _, ok := SystemRuleSpecByType("unknown"); ok {
		t.Fatal("unknown system type resolved")
	}
}

func retractionTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
}

func TestSystemRuleRetractionUsesCanonicalTagAndKeepsManualAssignments(t *testing.T) {
	for _, occasion := range []Occasion{Import, Manual} {
		t.Run(string(occasion), func(t *testing.T) {
			testSystemRuleRetraction(t, occasion)
		})
	}
}

func testSystemRuleRetraction(t *testing.T, occasion Occasion) {
	t.Helper()
	pool := retractionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`,
		userID, "u_"+userID, userID+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
	})

	insertTag := func(name string, isSystem bool, systemCode *string) string {
		var id string
		if err := pool.QueryRow(ctx,
			`INSERT INTO tags (user_id, name, color, is_system, system_code) VALUES ($1, $2, '#111111', $3, $4) RETURNING id::text`,
			userID, name, isSystem, systemCode).Scan(&id); err != nil {
			t.Fatalf("insert tag %s: %v", name, err)
		}
		return id
	}
	rtCode := "round_trip"
	frostCode := "frost"
	roundTripTag := insertTag("Rundtour", true, &rtCode)
	frostTag := insertTag("Frost", true, &frostCode)
	otherTag := insertTag("Other", false, nil)

	insertRule := func(systemType, conditions, actions string) {
		if _, err := pool.Exec(ctx, `
			INSERT INTO automation_rules (user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, trigger_event)
			VALUES ($1, $2, true, $2, true, -99, $3::jsonb, 'and', $4::jsonb, 'on_import')`,
			userID, systemType, conditions, actions); err != nil {
			t.Fatalf("insert rule %s: %v", systemType, err)
		}
	}
	insertRule("round_trip", `[{"field":"start_end_distance_m","op":"lte","value":200}]`,
		`[{"action":"add_tag","params":{"tag_id":"`+roundTripTag+`"}},{"action":"set_field","params":{"field":"is_round_trip","value":true}}]`)
	// A legacy edit pointed the frost rule at another tag; retraction must
	// still only touch the canonical Frost tag.
	insertRule("frost", `[{"field":"min_temperature_c","op":"lte","value":0}]`,
		`[{"action":"add_tag","params":{"tag_id":"`+otherTag+`"}}]`)

	insertActivity := func(provenance string) string {
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, is_round_trip, tags)
			VALUES ($1, $2, 'cycling', NOW(), true, ARRAY['Rundtour','Frost','Other'])`, id, userID); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		for _, tagID := range []string{roundTripTag, frostTag, otherTag} {
			if _, err := pool.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, $3)`, id, tagID, provenance); err != nil {
				t.Fatalf("insert junction: %v", err)
			}
		}
		return id
	}
	ruleActivity := insertActivity("rule")
	manualActivity := insertActivity("manual")

	allRules, err := db.ListRules(ctx, userID)
	if err != nil {
		t.Fatalf("ListRules: %v", err)
	}
	if occasion == Manual {
		for _, compare := range []bool{false, true} {
			preview, err := SimulateSavedRules(ctx, db, userID, "", compare, 0, 10)
			if err != nil {
				t.Fatalf("preview system retraction: %v", err)
			}
			matches := preview["matches"].([]map[string]any)
			if preview["total_matches"] != 1 || len(matches) != 1 || matches[0]["activity_id"] != ruleActivity {
				t.Fatalf("compare=%v: preview = %v, want only the activity with rule assignments", compare, matches)
			}
			actions := map[string]bool{}
			for _, hit := range matches[0]["rules"].([]map[string]any) {
				if hit["suppressed"] == false {
					action := hit["action"].(string)
					if action == "set_field" && hit["retracted_field"] != "is_round_trip" {
						t.Fatalf("compare=%v: incorrect flag reset summary: %v", compare, hit)
					}
					actions[action] = true
				}
			}
			if !actions["remove_tag: Rundtour"] || !actions["remove_tag: Frost"] || !actions["set_field"] || len(actions) != 3 {
				t.Fatalf("compare=%v: expected both canonical tag removals and flag reset, got %v", compare, actions)
			}
		}
	}
	for _, id := range []string{ruleActivity, manualActivity} {
		if _, err := ApplyRulesToActivity(ctx, db, id, userID, allRules, occasion); err != nil {
			t.Fatalf("ApplyRulesToActivity: %v", err)
		}
	}

	read := func(activityID string) (map[string]bool, bool) {
		rows, err := pool.Query(ctx, `SELECT t.name FROM activity_tags at JOIN tags t ON t.id = at.tag_id WHERE at.activity_id = $1`, activityID)
		if err != nil {
			t.Fatalf("read junctions: %v", err)
		}
		defer rows.Close()
		names := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan: %v", err)
			}
			names[name] = true
		}
		var roundTrip bool
		if err := pool.QueryRow(ctx, `SELECT is_round_trip FROM activities WHERE id = $1`, activityID).Scan(&roundTrip); err != nil {
			t.Fatalf("read is_round_trip: %v", err)
		}
		return names, roundTrip
	}

	names, roundTrip := read(ruleActivity)
	if names["Rundtour"] || names["Frost"] || !names["Other"] || roundTrip {
		t.Fatalf("rule activity junctions = %v, is_round_trip = %v; want only Other and false", names, roundTrip)
	}
	names, roundTrip = read(manualActivity)
	if !names["Rundtour"] || !names["Frost"] || !names["Other"] || !roundTrip {
		t.Fatalf("manual activity junctions = %v, is_round_trip = %v; want all kept and true", names, roundTrip)
	}
}
