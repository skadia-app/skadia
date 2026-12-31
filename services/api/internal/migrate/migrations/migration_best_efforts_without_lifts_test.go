package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_BestEffortsWithoutLifts(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "best_efforts_without_lifts")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	var want []string
	for category, queued := range map[string]bool{
		"dist_5km": true, "elev_500hm": true, "sup_longest_distance": true, "sup_most_elevation": true, "sup_biggest_climb": true,
		"power_5s": false, "sup_longest_duration": false,
	} {
		id := recordingsViewActivity(t, tx, user, nil)
		recordingsViewExec(t, tx, `INSERT INTO best_efforts (user_id, activity_id, category, sport_group, value_numeric, achieved_at)
			VALUES ($1, $2, $3, 'cycling', 1, now())`, user, id, category)
		if queued {
			want = append(want, id)
		}
	}

	// The database already has the migration.
	for _, sql := range []string{down, up} {
		recordingsViewExec(t, tx, `DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, user)
		recordingsViewExec(t, tx, sql)
	}
	rows, err := tx.Query(t.Context(), `SELECT activity_id::text FROM activity_derived_recompute_queue
		WHERE user_id = $1 AND bulk AND recompute_derived AND NOT recheck_totals`, user)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("queued = %v, want %v", got, want)
	}
	var indexes int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM pg_indexes
		WHERE indexname IN ('idx_best_efforts_ranking', 'idx_best_efforts_power') AND indexdef LIKE '%sport_group, suspicious, %'`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 2 {
		t.Errorf("%d ranking indexes separate suspicious efforts, want 2", indexes)
	}
}
