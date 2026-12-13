package migrations_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_AutomationRuleExecutionState_RoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, direction := range []string{"down", "up", "down", "up"} {
		paths, err := filepath.Glob("*_automation_rule_execution_state." + direction + ".sql")
		if err != nil || len(paths) != 1 {
			t.Fatalf("%s migration: %v %v", direction, paths, err)
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
		if direction == "up" {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM automation_rules WHERE gear_delivery_digest IS NOT NULL`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("restored approvals: %d %v", n, err)
			}
		}
	}
}
