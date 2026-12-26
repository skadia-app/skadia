package migrations_test

import (
	"strings"
	"testing"
)

func TestMigration_RecordingGroupExclusions_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "recording_group_exclusions")
	previous, _ := migrationSQLFilesByTopic(t, "automatic_primary_counting")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	var body string
	if err := tx.QueryRow(t.Context(), `SELECT prosrc FROM pg_proc WHERE oid =
		'public.counting_on_automatic_primary()'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(previous, "$$"+body+"$$") {
		t.Fatal("rollback did not restore the previous automatic choice trigger")
	}
	recordingsViewExec(t, tx, up)
	for _, role := range []string{"skadia_request", "skadia_readonly", "skadia_sql_agent", "skadia_tiles"} {
		checkCountingSQL(t, tx, `SELECT NOT has_function_privilege(public.skadia_db_role($1),
			'public.counting_carry_exclusions(uuid,uuid,uuid[])', 'EXECUTE')`, role)
	}

	user, other := recordingsViewUser(t, tx), recordingsViewUser(t, tx)
	chosen := recordingsViewActivity(t, tx, user, nil)
	old := recordingsViewActivity(t, tx, user, nil)
	foreign := recordingsViewActivity(t, tx, other, nil)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_gear = true WHERE id = $1`, foreign)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_load = true WHERE id = $1`, old)
	const carry = `SELECT public.counting_carry_exclusions($1, $2, $3::uuid[])`
	for range 2 {
		recordingsViewExec(t, tx, carry, user, chosen, []string{old, foreign})
		recordingsViewExec(t, tx, carry, user, foreign, []string{old})
	}
	checkCountingSQL(t, tx, `SELECT exclude_from_load AND NOT exclude_from_gear FROM activities WHERE id = $1`, chosen)
	checkCountingSQL(t, tx, `SELECT NOT exclude_from_load FROM activities WHERE id = $1`, foreign)
	checkCountingSQL(t, tx, `SELECT count(*) = 1 AND bool_and(user_id = $1 AND activity_id = $2)
		FROM counting_companion_changes WHERE user_id IN ($1, $3)`, user, chosen, other)
}
