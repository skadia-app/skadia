package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_MultisportValuesRecompute(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "multisport_values_recompute")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	activity := func(change string, parent *string) string {
		id := recordingsViewActivity(t, tx, user, parent)
		recordingsViewExec(t, tx, `UPDATE activities SET timezone = NULL, distance_m = NULL, elapsed_time_s = NULL, timer_time_s = NULL, moving_time_s = NULL WHERE id = $1`, id)
		if change != "" {
			recordingsViewExec(t, tx, `UPDATE activities SET `+change+` WHERE id = $1`, id)
		}
		return id
	}
	const values = "distance_m = 5000, elapsed_time_s = 1500, timer_time_s = 1500, moving_time_s = 1500"
	const complete = "timezone = 'Europe/Berlin', " + values
	multisport := func(change, leg string) string {
		id := activity(change, nil)
		activity(leg, &id)
		return id
	}
	noZone, emptyZone := multisport(values, complete), multisport("timezone = '', "+values, complete)
	noTime, empty := multisport("timezone = 'Europe/Berlin', distance_m = 5000, elapsed_time_s = 1500, timer_time_s = 1500", complete), multisport("", values)
	whole, nothingToTake, withoutLegs := multisport(complete, complete), multisport("", ""), activity("", nil)
	merged := activity("", nil)
	source := activity(complete, &merged)
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, user)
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
	want := []string{noZone, emptyZone, noTime, empty}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("queued = %v, want %v; not %s (complete), %s (legs without values), %s (no legs) or %s (merged)",
			got, want, whole, nothingToTake, withoutLegs, merged)
	}
}
