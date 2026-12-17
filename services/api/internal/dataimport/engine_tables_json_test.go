package dataimport

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Test 13: TestJSONBRoundtrip
// ---------------------------------------------------------------------------

// TestJSONBRoundtrip verifies that a JSONB column (automation_rules.actions)
// survives import as a proper object — not re-encoded as a JSON string.
func TestJSONBRoundtrip(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	ruleOldID := uuid.New().String()
	srcUser := uuid.New().String()

	actions := []any{
		map[string]any{"type": "add_tag", "params": map[string]any{"tag_id": uuid.New().String()}},
	}
	conditions := []any{map[string]any{"field": "sport_type", "op": "eq", "value": "running"}}

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"automation_rules": {"id", "user_id", "name", "is_active", "priority", "conditions", "actions"},
		},
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":         ruleOldID,
					"user_id":    srcUser,
					"name":       "JSONB Roundtrip Rule",
					"is_active":  true,
					"priority":   1,
					"conditions": conditions,
					"actions":    actions,
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Read back JSONB — it must be a proper object (not wrapped as a string).
	var actionsRaw []byte
	if err := pool.QueryRow(context.Background(),
		"SELECT actions FROM automation_rules WHERE user_id = $1 AND name = 'JSONB Roundtrip Rule'",
		userID,
	).Scan(&actionsRaw); err != nil {
		t.Fatalf("select automation_rules.actions: %v", err)
	}

	// actionsRaw must decode as a JSON array.
	var decoded []any
	if err := json.Unmarshal(actionsRaw, &decoded); err != nil {
		t.Fatalf("actions JSONB is not a JSON array: %v — raw: %s", err, actionsRaw)
	}
	if len(decoded) != 1 {
		t.Errorf("actions: want 1 element, got %d", len(decoded))
	}
}

// ---------------------------------------------------------------------------
// Test 14: TestJSONBRemapping
// ---------------------------------------------------------------------------

// TestJSONBRemapping verifies that UUID references embedded in JSONB columns
// (automation_rules.actions → tag_id) are remapped through the IDMap.
func TestJSONBRemapping(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	ruleOldID := uuid.New().String()
	tagOldID := uuid.New().String()

	// Build a rule whose action references tagOldID.
	actions := []any{
		map[string]any{
			"type":   "add_tag",
			"params": map[string]any{"tag_id": tagOldID},
		},
	}

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"tags":             {"id", "user_id", "name", "color", "text_color", "category"},
			"automation_rules": {"id", "user_id", "name", "is_active", "priority", "conditions", "actions"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "Remapped Tag",
				"color":      "#111111",
				"text_color": "#FFFFFF",
				"category":   "custom",
			},
		},
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":         ruleOldID,
					"user_id":    srcUser,
					"name":       "JSONB Remap Rule",
					"is_active":  true,
					"priority":   1,
					"conditions": []any{},
					"actions":    actions,
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Fetch the actual new tag ID from the DB.
	var newTagID string
	if err := pool.QueryRow(context.Background(),
		"SELECT id FROM tags WHERE user_id = $1 AND name = 'Remapped Tag'",
		userID,
	).Scan(&newTagID); err != nil {
		t.Fatalf("select tag: %v", err)
	}

	// Read back the rule's actions JSONB and check that tag_id was remapped.
	var actionsRaw []byte
	if err := pool.QueryRow(context.Background(),
		"SELECT actions FROM automation_rules WHERE user_id = $1 AND name = 'JSONB Remap Rule'",
		userID,
	).Scan(&actionsRaw); err != nil {
		t.Fatalf("select automation_rules.actions: %v", err)
	}

	var decodedActions []map[string]any
	if err := json.Unmarshal(actionsRaw, &decodedActions); err != nil {
		t.Fatalf("parse actions: %v", err)
	}
	if len(decodedActions) == 0 {
		t.Fatal("actions is empty")
	}

	params, _ := decodedActions[0]["params"].(map[string]any)
	if params == nil {
		t.Fatal("actions[0].params is nil")
	}
	gotTagID, _ := params["tag_id"].(string)
	if gotTagID == tagOldID {
		t.Errorf("tag_id was NOT remapped — still the old export UUID %q", tagOldID)
	}
	if gotTagID != newTagID {
		t.Errorf("tag_id remapped to %q, want new DB tag ID %q", gotTagID, newTagID)
	}
}

// ---------------------------------------------------------------------------
// Test: TestJSONBRemapNullColumn (regression case)
// ---------------------------------------------------------------------------

// TestJSONBRemapNullColumn verifies that rule import correctly skips NULL
// JSONB columns without error. The condition_groups column is nullable and
// included in jsonbRemapFields; when NULL the remap must skip it gracefully.
func TestJSONBRemapNullColumn(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	tagOldID := uuid.New().String()
	srcUser := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags":             {"id", "user_id", "name", "color", "text_color", "category"},
			"automation_rules": {"id", "user_id", "name", "is_active", "priority", "conditions", "actions"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "TestTag",
				"color":      "#000",
				"text_color": "#FFF",
				"category":   "custom",
			},
		},
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":         uuid.New().String(),
					"user_id":    srcUser,
					"name":       "NullConditionGroups",
					"is_active":  true,
					"priority":   1,
					"conditions": []any{},
					"actions":    []map[string]any{{"type": "add_tag", "params": map[string]any{"tag_id": tagOldID}}},
					// condition_groups intentionally absent → DB default NULL
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Rule should be imported with actions remapped and condition_groups NULL.
	var actionsRaw []byte
	var conditionGroupsRaw *[]byte
	err = pool.QueryRow(ctx,
		"SELECT actions, condition_groups FROM automation_rules WHERE user_id = $1 AND name = 'NullConditionGroups' LIMIT 1",
		userID,
	).Scan(&actionsRaw, &conditionGroupsRaw)
	if err != nil {
		t.Fatalf("query rule: %v", err)
	}
	if conditionGroupsRaw != nil {
		t.Error("condition_groups should be NULL")
	}
	// Verify actions were remapped (tag_id should NOT be the old ID).
	if bytes.Contains(actionsRaw, []byte(tagOldID)) {
		t.Error("actions still contain old tag_id — JSONB remap failed")
	}
	_ = result
}

func TestJSONBRemapPreservesNullWhenSiblingColumnChanges(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	tagOldID := uuid.New().String()
	srcUser := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"tags": {"id", "user_id", "name", "color", "text_color", "category"},
			"automation_rules": {"id", "user_id", "name", "is_active", "priority",
				"conditions", "condition_groups", "actions"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "SiblingTag",
				"color":      "#000",
				"text_color": "#FFF",
				"category":   "custom",
			},
		},
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":               uuid.New().String(),
					"user_id":          srcUser,
					"name":             "NullSiblingColumn",
					"is_active":        true,
					"priority":         1,
					"conditions":       []any{},
					"condition_groups": nil,
					"actions":          []map[string]any{{"type": "add_tag", "params": map[string]any{"tag_id": tagOldID}}},
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	if _, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var actionsRaw []byte
	var conditionGroupsRaw *[]byte
	if err := pool.QueryRow(ctx,
		"SELECT actions, condition_groups FROM automation_rules WHERE user_id = $1 AND name = 'NullSiblingColumn' LIMIT 1",
		userID,
	).Scan(&actionsRaw, &conditionGroupsRaw); err != nil {
		t.Fatalf("query rule: %v", err)
	}
	if conditionGroupsRaw != nil {
		t.Fatalf("condition_groups should remain SQL NULL when actions is remapped, got %s", string(*conditionGroupsRaw))
	}
	if bytes.Contains(actionsRaw, []byte(tagOldID)) {
		t.Fatal("actions still contain old tag_id")
	}
}

// ---------------------------------------------------------------------------
// Test: TestJSONBRemapMissingEntity
// ---------------------------------------------------------------------------

// TestJSONBRemapMissingEntity verifies that JSONB UUID references to entities
// NOT in the export are preserved as-is (not remapped to phantom UUIDs and
// not dropped from the JSONB structure).
func TestJSONBRemapMissingEntity(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	srcUser := uuid.New().String()
	// gear_id that is NOT exported (no gear.json in the ZIP).
	missingGearID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/automation_rules.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":         uuid.New().String(),
					"user_id":    srcUser,
					"name":       "MissingGearRule",
					"is_active":  true,
					"priority":   1,
					"conditions": []any{},
					"actions": []any{
						map[string]any{
							"type":   "set_gear",
							"params": map[string]any{"gear_id": missingGearID},
						},
					},
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	_, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Read back the rule's actions JSONB.
	var actionsRaw []byte
	err = pool.QueryRow(ctx,
		"SELECT actions FROM automation_rules WHERE user_id = $1 AND name = 'MissingGearRule'",
		userID,
	).Scan(&actionsRaw)
	if err != nil {
		t.Fatalf("select automation_rules.actions: %v", err)
	}

	var decodedActions []map[string]any
	if err := json.Unmarshal(actionsRaw, &decodedActions); err != nil {
		t.Fatalf("parse actions: %v", err)
	}
	if len(decodedActions) == 0 {
		t.Fatal("actions is empty")
	}

	params, ok := decodedActions[0]["params"].(map[string]any)
	if !ok {
		t.Fatal("params is not a map")
	}

	// gear_id should be preserved as the original UUID (not remapped, not dropped).
	gearID, ok := params["gear_id"].(string)
	if !ok {
		t.Fatal("gear_id is missing from params — walkAndRemap dropped it instead of preserving")
	}
	if gearID != missingGearID {
		t.Errorf("gear_id should be preserved as original %q, got %q", missingGearID, gearID)
	}
}
