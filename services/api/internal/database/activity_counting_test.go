package database

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// Right after a large import the planner has no statistics about the account and
// expects a single activity. The conditions must not read all activities of the
// account for each one then, which took minutes for a few hundred.
func TestCountingConditionsWithoutStatistics(t *testing.T) {
	const activities = 400
	f := newVisibilityFixture(t)
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	// Not committed, so no automatic ANALYZE sees them.
	if _, err := tx.Exec(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, computed_tss, has_gps)
		SELECT $1, 'cycling', $2::timestamptz + n * interval '1 day', 50, true FROM generate_series(1, $3::int) n`,
		f.userID, time.Date(2024, 1, 1, 8, 0, 0, 0, time.UTC), activities); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `SET LOCAL statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	check := func(name, condition string) {
		t.Helper()
		start := time.Now()
		var n int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM activities a WHERE a.user_id = $1 AND `+condition, f.userID).Scan(&n); err != nil {
			t.Fatalf("%s: %v after %v", name, err, time.Since(start))
		}
		if n != activities {
			t.Errorf("%s: %d activities, want %d", name, n, activities)
		}
	}
	check("visible", VisibleActivitySQL())
	check("counted", CountedActivitySQL(CountingLoad))
	check("counted, whole pool", countedActivitiesOfUserSQL(CountingLoad, "$1"))
	check("contributes to places", contributesToPlacesSQL("$1"))

	// The row policies of a request compare the account as well.
	if _, err := tx.Exec(t.Context(), `SELECT set_config('app.current_user_id', $1, true)`, f.userID); err != nil {
		t.Fatal(err)
	}
	role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
	if _, err := tx.Exec(t.Context(), `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	check("counted, whole pool, in a request", countedActivitiesOfUserSQL(CountingLoad, "$1"))
}
