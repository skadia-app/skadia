package migrations_test

import "testing"

// Only the up migration records a change of the visibility; every other
// recorded change stays recorded in both directions.
func TestMigration_CountingChangesOnVisibility_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "counting_changes_on_visibility")
	tx := recordingsViewTx(t)
	activity := recordingsViewActivity(t, tx, recordingsViewUser(t, tx), nil)
	recorded := func(update string) bool {
		t.Helper()
		recordingsViewExec(t, tx, `DELETE FROM counting_changes WHERE activity_id = $1`, activity)
		recordingsViewExec(t, tx, `UPDATE activities SET `+update+` WHERE id = $1`, activity)
		var found bool
		if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM counting_changes WHERE activity_id = $1)`, activity).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	visibilities := []string{"public", "private", "public"}
	check := func(step string, want bool) {
		t.Helper()
		if got := recorded(`visibility = '` + visibilities[0] + `'`); got != want {
			t.Errorf("%s: change of the visibility recorded = %t, want %t", step, got, want)
		}
		visibilities = visibilities[1:]
		if !recorded(`exclude_from_stats = NOT exclude_from_stats`) || !recorded(`started_at = started_at + interval '1 minute'`) {
			t.Errorf("%s: another change is not recorded", step)
		}
		if recorded(`title = 'Synthetic'`) {
			t.Errorf("%s: a new title is recorded", step)
		}
	}
	check("applied", true)
	recordingsViewExec(t, tx, down)
	check("after down", false)
	recordingsViewExec(t, tx, up)
	check("after up", true)
}
