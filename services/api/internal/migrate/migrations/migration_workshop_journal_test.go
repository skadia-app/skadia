package migrations_test

import (
	"strings"
	"testing"
)

func TestMigration_WorkshopJournal_BeforeReferenceIndex(t *testing.T) {
	pool := migrationTestPool(t)
	var def string
	if err := pool.QueryRow(t.Context(), `SELECT indexdef FROM pg_indexes WHERE tablename='workshop_operations' AND indexname='workshop_before_operations'`).Scan(&def); err != nil {
		t.Fatalf("before_id index: %v", err)
	}
	if !strings.Contains(def, "(user_id, before_id)") {
		t.Fatalf("before_id index: %s", def)
	}
}
