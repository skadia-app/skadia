package migrations_test

import (
	"strings"
	"testing"
)

// That the rows stay the same is covered by
// TestMigration_ActivityRecordingsView_KeepsRule, which runs on the newest view.
func TestMigration_ActivityRecordingsViewJoins_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_recordings_view_joins")
	tx := recordingsViewTx(t)
	_, areas := migrationSQLFilesByTopic(t, "activity_counting_areas")
	recordingsViewExec(t, tx, areas) // Compare the definitions before the per-area flags.
	state := func() (definition, privileges, statistics string) {
		if err := tx.QueryRow(t.Context(), `SELECT pg_get_viewdef(oid), relacl::text || reloptions::text,
			(SELECT COALESCE(reloptions::text, '') FROM pg_class WHERE oid = 'public.activities'::regclass) FROM pg_class
			WHERE oid = 'public.skadia_activity_recordings'::regclass`).Scan(&definition, &privileges, &statistics); err != nil {
			t.Fatal(err)
		}
		return definition, privileges, statistics
	}
	definition, privileges, statistics := state()
	if !strings.Contains(statistics, "autovacuum_analyze_scale_factor") {
		t.Errorf("options of activities: %q", statistics)
	}
	recordingsViewExec(t, tx, down)
	if before, kept, options := state(); before == definition || kept != privileges || strings.Contains(options, "autovacuum_analyze") {
		t.Errorf("after down: definition changed %v, privileges %s, want %s, options of activities %q", before != definition, kept, privileges, options)
	}
	recordingsViewExec(t, tx, up)
	if again, kept, options := state(); again != definition || kept != privileges || options != statistics {
		t.Errorf("after up: privileges %s, want %s, options of activities %q, definition:\n%s", kept, privileges, options, again)
	}
}
