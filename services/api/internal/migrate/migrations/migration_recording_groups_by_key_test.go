package migrations_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_RecordingGroupsByKey_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "recording_groups_by_key")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	parent := recordingsViewActivity(t, tx, user, nil)
	recordingsViewActivity(t, tx, user, &parent)
	recordingsViewActivity(t, tx, user, nil)
	type state struct{ definition, access, rows string }
	read := func() (s state) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `SELECT pg_get_viewdef(oid), relacl::text || reloptions::text,
			(SELECT string_agg(r::text, ' ' ORDER BY activity_id) FROM skadia_activity_recordings r WHERE user_id = $1)
			FROM pg_class WHERE oid = 'public.skadia_activity_recordings'::regclass`, user).Scan(&s.definition, &s.access, &s.rows); err != nil {
			t.Fatal(err)
		}
		return s
	}
	now := read()
	recordingsViewExec(t, tx, down)
	before := read()
	if before.definition == now.definition || before.access != now.access || before.rows != now.rows {
		t.Errorf("after down: %+v, want another definition of %+v", before, now)
	}
	recordingsViewExec(t, tx, up)
	if again := read(); again != now {
		t.Errorf("after up: %+v, want %+v", again, now)
	}
}

// With the row rules of an account, the group of a recording has to be found by
// its key. Otherwise the access to every member of every group is checked.
func TestMigration_RecordingGroupsByKey_LooksUpOneMember(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "recording_groups_by_key")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	// Enough rows, and fresh statistics, so that the plan does not depend on
	// what other tests left in the tables.
	recordingsViewExec(t, tx, `SET LOCAL session_replication_role = replica`)
	recordingsViewExec(t, tx, `WITH made AS (
			INSERT INTO activities (id, user_id, sport_type, started_at)
			SELECT gen_random_uuid(), $1, 'cycling', now() FROM generate_series(1, 4000) RETURNING id
		), pairs AS (
			SELECT id, (row_number() OVER () + 1) / 2 AS pair FROM made
		), groups AS (
			SELECT pair, gen_random_uuid() AS group_id FROM pairs GROUP BY pair
		), stored AS (
			INSERT INTO recording_groups (id, user_id) SELECT group_id, $1 FROM groups
		)
		INSERT INTO recording_group_members (group_id, activity_id) SELECT group_id, id FROM pairs JOIN groups USING (pair)`, user)
	recordingsViewExec(t, tx, `ANALYZE activities, recording_groups, recording_group_members, activity_fusion_memberships`)
	recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true)`, user)
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	byKey := func() (bool, string) {
		t.Helper()
		var plan string
		recordingsViewExec(t, tx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize())
		if err := tx.QueryRow(t.Context(), `EXPLAIN (FORMAT JSON, COSTS OFF)
			SELECT outing_id FROM skadia_activity_contributions WHERE activity_id = gen_random_uuid()`).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		recordingsViewExec(t, tx, `RESET ROLE`)
		if !strings.Contains(plan, "app.current_user_id") {
			t.Fatalf("read without the rules of the account:\n%s", plan)
		}
		return regexp.MustCompile(`"Alias": "member",[^{}]*"Index Cond"`).MatchString(plan), plan
	}
	if ok, plan := byKey(); !ok {
		t.Errorf("reads every member of every group:\n%s", plan)
	}
	recordingsViewExec(t, tx, down)
	if ok, plan := byKey(); ok {
		t.Errorf("the former view finds the group by its key, too, so this test shows nothing:\n%s", plan)
	}
}
