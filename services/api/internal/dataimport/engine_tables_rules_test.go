package dataimport

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestAutomationRuleImportDoesNotLetSeededSystemRuleSwallowExportedState(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	db := &database.DB{Pool: pool}
	if err := automation.EnsureSystemArtifacts(ctx, db, userID); err != nil {
		t.Fatalf("seed system artifacts: %v", err)
	}

	srcUser := uuid.New().String()
	srcLiftTagID := uuid.New().String()
	srcRuleID := uuid.New().String()
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"tags": {"id", "user_id", "name", "color", "text_color", "category", "is_system"},
			"automation_rules": {
				"id", "user_id", "name", "is_active", "priority", "conditions",
				"actions", "is_system", "system_type", "trigger_event", "updated_at",
			},
		},
		tags: []map[string]any{
			{
				"id": srcLiftTagID, "user_id": srcUser, "name": "Lift",
				"color": "#111111", "text_color": "#FFFFFF", "category": "system",
				"is_system": true,
			},
		},
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id": srcRuleID, "user_id": srcUser, "name": "Lift",
					"is_active": false, "priority": -123,
					"conditions": []map[string]any{{"field": "has_lift", "op": "eq", "value": true}},
					"actions": []map[string]any{
						{"action": "add_tag", "params": map[string]any{"tag_id": srcLiftTagID}},
					},
					"is_system": true, "system_type": "lift_detected",
					"trigger_event": "on_enrichment_complete", "updated_at": "2023-02-01T10:00:00Z",
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var isActive bool
	var priority int
	if err := pool.QueryRow(ctx, `
		SELECT is_active, priority
		FROM automation_rules
		WHERE user_id = $1 AND is_system = true AND system_type = 'lift_detected' AND version = 2 AND updated_at = '2023-02-01T10:00:00Z'
	`, userID).Scan(&isActive, &priority); err != nil {
		t.Fatalf("query system rule: %v", err)
	}
	if isActive {
		t.Fatal("imported system rule is_active=false was swallowed by pre-seeded rule")
	}
	if priority != -123 {
		t.Fatalf("priority = %d, want imported value -123", priority)
	}
}

func TestAutomationRuleImportAcceptsLegacyObjectConditions(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"automation_rules": {"id", "user_id", "name", "is_active", "priority", "conditions", "actions", "created_at"},
		},
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id": uuid.New().String(), "user_id": srcUser,
					"name": "Legacy Conditions Object", "is_active": true, "priority": 7, "created_at": "2020-06-03T08:00:00Z",
					"conditions": map[string]any{
						"operator": "AND",
						"rules": []map[string]any{
							{"field": "distance_m", "op": "gte", "value": 1000},
						},
					},
					"actions": []map[string]any{},
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	if _, err := newEngine(pool).RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var conditions []byte
	if err := pool.QueryRow(ctx, `
		SELECT conditions
		FROM automation_rules
		WHERE user_id = $1 AND name = 'Legacy Conditions Object' AND version = 1 AND updated_at = created_at
	`, userID).Scan(&conditions); err != nil {
		t.Fatalf("query imported rule: %v", err)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(conditions), []byte("[")) {
		t.Fatalf("legacy object conditions were not normalized to array: %s", conditions)
	}
}

func TestRuleRestorePreservesLocalSystemActionsAndDisablesInvalidLegacyRules(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	user := createTestUser(t, pool)
	db := &database.DB{Pool: pool}
	if err := automation.EnsureSystemArtifacts(ctx, db, user); err != nil {
		t.Fatal(err)
	}
	source := uuid.NewString()
	var rows []map[string]any
	for _, kind := range []string{"lift_detected", "unknown_rule", "commute_auto", "indoor_sync", ""} {
		row := map[string]any{"id": uuid.NewString(), "user_id": source, "name": "Imported " + kind, "is_system": kind != "", "is_active": kind == "", "priority": 99,
			"conditions": []map[string]any{{"field": "distance_m", "op": "gt", "value": 2}},
			"actions":    []map[string]any{{"action": "notify", "params": map[string]any{"template": "test"}}}}
		if kind != "" {
			row["system_type"] = kind
		} else {
			row["conditions"] = []map[string]any{{"field": "time_of_day", "op": "eq", "value": "morgen"}}
		}
		rows = append(rows, row)
	}
	zip := buildExportZip(t, zipBuildOpts{sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), extraFiles: map[string][]byte{"data/automation_rules.json": mustMarshalJSON(t, rows)}})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zip), TargetUserID: user})
	if err != nil || result.EntitiesFailed != 0 || len(result.Warnings) < len(rows) {
		t.Fatalf("diagnostics: %v %+v", err, result)
	}
	var invalid, disabled int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE is_system AND (name LIKE 'Imported %' OR priority=99 OR NOT is_active)),count(*) FILTER(WHERE NOT is_system AND name LIKE 'Imported %' AND NOT is_active AND conditions::text LIKE '%morgen%') FROM automation_rules WHERE user_id=$1`, user).Scan(&invalid, &disabled); err != nil || invalid != 0 || disabled != 1 {
		t.Fatalf("changed system=%d disabled=%d err=%v", invalid, disabled, err)
	}
}

func TestRuleRestoreRebuildsProcessingStateWithoutDeliveryConsent(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	user := createTestUser(t, pool)
	source := uuid.NewString()
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID:    source,
		schemaMigration: currentSchemaMigration(t, pool),
		activities: []map[string]any{{
			"id": uuid.NewString(), "user_id": source, "title": "Restored run",
			"sport_type": "running", "started_at": "2024-05-07T10:00:00Z",
			"rule_pending_gear_ids": []string{uuid.NewString()}, "rule_unavailable_sources": []string{}, "rule_gear_handoff_until": "2099-01-01T00:00:00Z",
		}},
		extraFiles: map[string][]byte{"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{{
			"id": uuid.NewString(), "user_id": source, "name": "Restored service reminder",
			"trigger_event": "on_gear_usage_update", "gear_delivery_digest": strings.Repeat("a", 32),
			"conditions": []map[string]any{{"field": "gear_total_activities", "op": "gt", "value": 2}},
			"actions":    []map[string]any{{"action": "notify", "params": map[string]any{"template": "Service"}}},
		}})},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: user})
	if err != nil || result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v %+v", err, result)
	}
	var safe bool
	if err := pool.QueryRow(ctx, `SELECT cardinality(rule_pending_gear_ids)=0 AND rule_gear_handoff_until IS NULL AND rule_unavailable_sources @> $2::text[]
		FROM activities WHERE user_id=$1 AND title='Restored run'`, user, append(database.ImportRuleSources(), "gear", "track")).Scan(&safe); err != nil || !safe {
		t.Fatalf("restored activity state: safe=%v err=%v", safe, err)
	}
	if err := pool.QueryRow(ctx, `SELECT is_active AND gear_delivery_digest IS NULL
		FROM automation_rules WHERE user_id=$1 AND name='Restored service reminder'`, user).Scan(&safe); err != nil || !safe {
		t.Fatalf("restored gear state: safe=%v err=%v", safe, err)
	}
}

func TestRuleConditionReferencesRemapOnlyIDOperands(t *testing.T) {
	old, target := uuid.NewString(), uuid.NewString()
	for _, field := range []string{"gear_id", "sensor_device_ids", "recording_device_id", "has_segment_effort", "title"} {
		t.Run(field, func(t *testing.T) {
			cond := map[string]any{"field": field, "value": old}
			list := []any{old}
			row := map[string]any{
				"conditions": []any{cond},
				"branches":   []any{map[string]any{"condition_groups": []any{map[string]any{"conditions": []any{map[string]any{"field": field, "value": list}}}}}},
			}
			if err := mapRuleConditionIDs(row, func(_ string, id string) string {
				if id != old {
					t.Fatalf("already remapped operand %q", id)
				}
				return target
			}); err != nil {
				t.Fatal(err)
			}
			want := target
			if field == "title" {
				want = old
			}
			if cond["value"] != want || list[0] != want {
				t.Fatalf("scalar=%v list=%v want %v", cond["value"], list, want)
			}
		})
	}
}

func TestRuleRestoreRemapsPrimaryGearBeforeValidation(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	user, source, oldID := createTestUser(t, pool), uuid.NewString(), uuid.NewString()
	path := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{"id": oldID, "user_id": source, "name": "Example bike", "type": "bike", "status": "active"}},
		extraFiles: map[string][]byte{"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{{
			"id": uuid.NewString(), "user_id": source, "name": "Exclude bike", "is_active": true, "trigger_event": "on_enrichment_complete",
			"conditions": []map[string]any{{"field": "gear_id", "op": "neq", "value": oldID}},
			"actions":    []map[string]any{{"action": "notify", "params": map[string]any{"template": "Ride"}}},
		}})},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, path), TargetUserID: user})
	if err != nil || result.EntitiesFailed != 0 {
		t.Fatalf("restore: %v, %+v", err, result)
	}
	var matched bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM automation_rules r
	JOIN gear g ON g.user_id=r.user_id AND g.id::text = r.conditions->0->>'value'
	WHERE r.user_id=$1 AND r.is_active AND r.name='Exclude bike' AND g.id<>$2)`, user, oldID).Scan(&matched); err != nil || !matched {
		t.Fatalf("restored rule lost its equipment reference: %v, %+v", err, result)
	}
}
