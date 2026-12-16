package dataimport

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestLightAndTemperatureDefaultsMigration(t *testing.T) {
	file := fmt.Sprintf("%06d_frost_and_night_rule_defaults.up.sql", lightAndTemperatureDefaultsMigration)
	if _, err := os.Stat(filepath.Join("..", "migrate", "migrations", file)); err != nil {
		t.Fatalf("restore schema boundary does not match the migration: %v", err)
	}
}

func TestRuleRestoreLegacySystemDefaults(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	db := &database.DB{Pool: pool}
	for _, variant := range []string{"defaults", "custom threshold", "custom behavior", "modern archive"} {
		t.Run(variant, func(t *testing.T) {
			user := createTestUser(t, pool)
			if err := automation.EnsureSystemArtifacts(ctx, db, user); err != nil {
				t.Fatal(err)
			}
			source := uuid.NewString()
			var tags, rows []map[string]any
			for _, def := range []struct {
				code, name, field   string
				priority, threshold int
			}{
				{"frost", "Frost", "min_temperature_c", -98, 0},
				{"nacht", "Nacht", "sun_elevation", -97, -6},
			} {
				id := uuid.NewString()
				tags = append(tags, map[string]any{
					"id": id, "user_id": source, "name": def.name, "is_system": true, "system_code": def.code,
					"color": "#4499AA", "text_color": "#FFFFFF", "category": "system",
				})
				if variant == "custom threshold" {
					def.threshold--
				}
				rows = append(rows, map[string]any{
					"id": uuid.NewString(), "user_id": source, "name": def.name,
					"is_system": true, "system_type": def.code, "is_active": false, "priority": def.priority,
					"conditions":       []any{map[string]any{"field": def.field, "op": "lte", "value": def.threshold}},
					"actions":          []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": id}}},
					"conditions_logic": "and", "trigger_event": "on_import", "stop_on_match": variant == "custom behavior",
					"apply_retroactively": false, "created_at": "2023-02-01T10:00:00Z",
				})
			}
			migration := 442 // Last schema before rule revisions and timestamps.
			if variant == "modern archive" {
				migration = currentSchemaMigration(t, pool)
			}
			archive := buildExportZip(t, zipBuildOpts{
				sourceUserID: source, schemaMigration: migration, tags: tags,
				columns: map[string][]string{
					"tags": {"id", "user_id", "name", "color", "text_color", "category", "is_system", "system_code"},
					"automation_rules": {"id", "user_id", "name", "is_active", "priority", "conditions", "actions", "is_system",
						"system_type", "trigger_event", "conditions_logic", "stop_on_match", "apply_retroactively", "created_at"},
				},
				extraFiles: map[string][]byte{"data/automation_rules.json": mustMarshalJSON(t, rows)},
			})
			result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: user})
			if err != nil || result.EntitiesFailed != 0 {
				t.Fatalf("restore: %v %+v", err, result)
			}
			for _, row := range rows {
				code := row["system_type"].(string)
				trigger := "on_import"
				conditions := json.RawMessage(mustMarshalJSON(t, row["conditions"]))
				if variant == "defaults" {
					spec, _ := automation.SystemRuleSpecByType(code)
					conditions = json.RawMessage(spec.Conditions)
					trigger = spec.TriggerEvent
				}
				var got json.RawMessage
				var valid bool
				err := pool.QueryRow(ctx, `SELECT r.conditions,
					NOT r.is_active AND r.version=2 AND r.updated_at='2023-02-01T10:00:00Z'
					AND r.trigger_event=$3 AND r.stop_on_match=$4
					AND r.actions->0->'params'->>'tag_id'=t.id::text
					FROM automation_rules r JOIN tags t ON t.user_id=r.user_id AND t.system_code=r.system_type
					WHERE r.user_id=$1 AND r.system_type=$2`, user, code, trigger, row["stop_on_match"]).Scan(&got, &valid)
				if err != nil || !valid || !jsonSemanticEqual(got, conditions) {
					t.Fatalf("%s restore: valid=%t got=%s want=%s err=%v warnings=%v", code, valid, got, conditions, err, result.Warnings)
				}
			}
		})
	}
}
