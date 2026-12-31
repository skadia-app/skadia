package migrations_test

import (
	"strings"
	"testing"
)

// Nobody recorded who set the visibility of the activities stored so far. New
// ones start without a value set by hand.
func TestMigration_ActivityManualFields_MarksStoredActivities(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_manual_fields")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	user := recordingsViewUser(t, tx)
	stored := recordingsViewActivity(t, tx, user, nil)
	// The insert queues trigger events that would block the ALTER.
	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	recordingsViewExec(t, tx, up)
	added := recordingsViewActivity(t, tx, user, nil)
	for id, want := range map[string]string{stored: "{unknown_visibility}", added: "{}"} {
		var got string
		if err := tx.QueryRow(t.Context(), `SELECT manual_fields::text FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("manual_fields = %s, want %s", got, want)
		}
	}
}

// An exclusion that moves to another main recording takes its mark along. The
// rollback brings the earlier function back.
func TestMigration_ActivityManualFields_CarriesMarks(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_manual_fields")
	previous, _ := migrationSQLFilesByTopic(t, "recording_group_exclusions")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	var body string
	if err := tx.QueryRow(t.Context(), `SELECT prosrc FROM pg_proc WHERE oid =
		'public.counting_carry_exclusions(uuid,uuid,uuid[])'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(previous, "$$"+body+"$$") {
		t.Fatal("rollback did not restore the previous function")
	}
	recordingsViewExec(t, tx, up)

	user := recordingsViewUser(t, tx)
	chosen, byHand, byRule := recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_load = true, manual_fields = '{hide_map}' WHERE id = $1`, chosen)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_load = true, exclude_from_totals = true, is_virtual = true, exclude_from_heatmap = true,
		manual_fields = '{exclude_from_gear,exclude_from_heatmap,exclude_from_load,exclude_from_totals,visibility}' WHERE id = $1`, byHand)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_records = true WHERE id = $1`, byRule)
	for range 2 {
		recordingsViewExec(t, tx, `SELECT public.counting_carry_exclusions($1, $2, $3::uuid[])`, user, chosen, []string{byHand, byRule})
	}
	checkCountingSQL(t, tx, `SELECT exclude_from_load AND exclude_from_totals AND exclude_from_records AND NOT exclude_from_gear AND NOT exclude_from_heatmap
		AND manual_fields = '{exclude_from_load,exclude_from_totals,hide_map}' FROM activities WHERE id = $1`, chosen)
	checkCountingSQL(t, tx, `SELECT count(*) = 1 FROM counting_companion_changes WHERE activity_id = $1`, chosen)
}
