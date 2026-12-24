package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_BestEffortsOfAllRecordings(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "best_efforts_of_all_recordings")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	activity := func(change string) string {
		id := recordingsViewActivity(t, tx, user, nil)
		if change != "" {
			recordingsViewExec(t, tx, `UPDATE activities SET `+change+` WHERE id = $1`, id)
		}
		return id
	}
	counted, merged := activity(""), activity("")
	excluded, secondary, source := activity("exclude_from_stats = true"), activity("is_group_secondary = true"), activity("")
	withEfforts, multisport := activity("exclude_from_stats = true"), activity("exclude_from_stats = true, num_sessions = 3")
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, user)
	recordingsViewExec(t, tx, `INSERT INTO best_efforts (user_id, activity_id, category, sport_group, elapsed_time_s, achieved_at)
		VALUES ($1, $2, 'dist_5km', 'running', 1200, now())`, user, withEfforts)
	recordingsViewExec(t, tx, `DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, user)

	recordingsViewExec(t, tx, up)
	recordingsViewExec(t, tx, down)
	rows, err := tx.Query(t.Context(), `SELECT activity_id::text FROM activity_derived_recompute_queue
		WHERE user_id = $1 AND bulk AND recompute_derived AND NOT recheck_totals`, user)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{excluded, secondary, source}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("queued = %v, want %v; not %s (counts), %s (fused), %s (has efforts) or %s (multisport)",
			got, want, counted, merged, withEfforts, multisport)
	}
}
