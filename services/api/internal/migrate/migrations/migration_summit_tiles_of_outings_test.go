package migrations_test

import (
	"strings"
	"testing"
)

// Going down and up again must leave the function secure and with the view of the
// step.
func TestMigration_SummitTilesOfOutings_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "summit_tiles_of_outings")
	tx := recordingsViewTx(t)
	check := func(step string, outings bool) {
		t.Helper()
		assertSummitsMvtSecurity(t, tx, step)
		var definition string
		if err := tx.QueryRow(t.Context(), `SELECT pg_get_functiondef('public.summits_mvt'::regproc)`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(definition, "skadia_outing_contributions") != outings || strings.Contains(definition, "skadia_activity_contributions") == outings {
			t.Errorf("%s: the tiles read the wrong view, want that of the outings: %t", step, outings)
		}
	}
	check("applied", true)
	recordingsViewExec(t, tx, down)
	check("after down", false)
	recordingsViewExec(t, tx, up)
	check("after up", true)
}
