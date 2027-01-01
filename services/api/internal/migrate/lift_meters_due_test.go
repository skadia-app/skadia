package migrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The meters of every stored lift ride are due after the migration, and so are
// those of a ride that a process of an older version adds. Nothing else about
// the rides changes, and the sweep that looks for them may read the column.
func TestMigration_LiftMetersDue(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{}
	for _, way := range []string{"up", "down"} {
		names, err := filepath.Glob("migrations/*_lift_meters_due." + way + ".sql")
		if err != nil || len(names) != 1 {
			t.Fatalf("migration: %q, %v", names, err)
		}
		raw, err := os.ReadFile(names[0])
		if err != nil {
			t.Fatal(err)
		}
		files[way] = string(raw)
	}
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	registered := func() (rights, issues int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM skadia_rules.purpose WHERE task = 'upkeep' AND rel = 'activity_lift_candidates'),
			(SELECT count(*) FROM skadia_rules.registration_issues WHERE rel <> '_test_meta')`).Scan(&rights, &issues); err != nil {
			t.Fatal(err)
		}
		return rights, issues
	}
	user, activity := uuid.NewString(), uuid.NewString()
	execRuleSQL(t, tx, `INSERT INTO users (id, username, registration_source) VALUES ($1, $2, 'test')`, user, "lift-meters-"+user[:8])
	execRuleSQL(t, tx, `INSERT INTO activities (id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status)
		VALUES ($1, $2, 'alpine_skiing', 'Test day', now(), $3, 'private', 'complete')`, activity, user, "lift-meters-"+activity)
	ride := func(hours int) {
		t.Helper()
		execRuleSQL(t, tx, `INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, confirmed)
			VALUES ($1, now() + make_interval(hours => $2), now() + make_interval(hours => $2, mins => 5), 300, 120, 0, true)`, activity, hours)
	}
	execRuleSQL(t, tx, files["down"])
	if rights, issues := registered(); rights != 0 || issues != 0 {
		t.Errorf("after going back: %d rights, %d issues", rights, issues)
	}
	ride(0)
	execRuleSQL(t, tx, files["up"])
	ride(1)
	if rights, issues := registered(); rights != 1 || issues != 0 {
		t.Errorf("after going forward again: %d rights, %d issues", rights, issues)
	}
	var due int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND meters_due_at <= now() AND confirmed AND ascent_m = 120 AND duration_s = 300`, activity).Scan(&due); err != nil || due != 2 {
		t.Errorf("%d of 2 rides due, %v", due, err)
	}
}
