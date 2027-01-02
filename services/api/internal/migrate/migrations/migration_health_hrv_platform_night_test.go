package migrations_test

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Both directions replace only the body of the function. Going back restores
// the one of the migration that created it.
func TestMigration_HealthHRVPlatformNight_KeepsFormAndRights(t *testing.T) {
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
	const signature = "health_hrv_days(uuid,date,date,text,timestamptz)"
	state := func() (frame, body string) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `SELECT (to_jsonb(p) - 'prosrc' || jsonb_build_object(
				'callers', (SELECT to_jsonb(callers) FROM skadia_rules.routine WHERE signature = 'public.'||$1)))::text, prosrc
			FROM pg_proc p WHERE oid = $1::regprocedure`, signature).Scan(&frame, &body); err != nil {
			t.Fatal(err)
		}
		return frame, body
	}
	up, down := migrationSQLFilesByTopic(t, "health_hrv_platform_night")
	frame, body := state()
	for _, step := range []struct{ sql, body string }{{down, bodyOfFunction(t, readMigrationSQL(t, "*_health_hrv_days.up.sql"))}, {up, body}} {
		if _, err := tx.Exec(t.Context(), step.sql); err != nil {
			t.Fatal(err)
		}
		if gotFrame, gotBody := state(); gotFrame != frame || gotBody != step.body {
			t.Errorf("form or rights changed: %t, body differs: %t", gotFrame != frame, gotBody != step.body)
		}
	}
	if !strings.Contains(frame, "tool_ro") {
		t.Errorf("the function is not registered: %s", frame)
	}
}

// bodyOfFunction returns the text between the first two dollar quotes.
func bodyOfFunction(t *testing.T, sql string) string {
	t.Helper()
	parts := strings.SplitN(sql, "$$", 3)
	if len(parts) != 3 {
		t.Fatal("no function body")
	}
	return parts[1]
}
