package migrations_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Settle every membership change with the same deferred trigger used on commit.
func automaticCountingGroup(t *testing.T, tx pgx.Tx, user string) func(...string) {
	t.Helper()
	group := uuid.NewString()
	recordingsViewExec(t, tx, `INSERT INTO recording_groups (id, user_id) VALUES ($1, $2)`, group, user)
	return func(members ...string) {
		t.Helper()
		recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id)
			SELECT $1, id FROM unnest($2::uuid[]) AS id`, group, members)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL DEFERRED`)
	}
}

func TestMigration_AutomaticPrimaryCounting_GroupAndSwitch(t *testing.T) {
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	recording := func(hours int) string {
		id := recordingsViewActivity(t, tx, user, nil)
		recordingsViewExec(t, tx, `UPDATE activities SET ended_at = started_at + make_interval(hours => $2) WHERE id = $1`, id, hours)
		return id
	}
	first, longer, longest := recording(1), recording(2), recording(3)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_totals = true, exclude_from_load = true,
		exclude_from_records = true, exclude_from_heatmap = true WHERE id = $1`, first)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_segments = true, exclude_from_places = true WHERE id = $1`, longer)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_gear = true WHERE id = $1`, longest)
	join := automaticCountingGroup(t, tx, user)
	join(first, longer)
	checkCountingSQL(t, tx, `SELECT NOT in_totals AND NOT in_load AND NOT in_records AND NOT in_segments
		AND NOT in_places AND NOT in_heatmap AND in_gear FROM skadia_counted_activities WHERE activity_id = $1`, longer)

	// The first recording still has load excluded, but the current primary
	// counts again. Joining another device must preserve that correction.
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_load = false WHERE id = $1`, longer)
	join(longest)
	checkCountingSQL(t, tx, `SELECT NOT in_totals AND in_load AND NOT in_records AND NOT in_segments
		AND NOT in_places AND NOT in_heatmap AND NOT in_gear FROM skadia_counted_activities WHERE activity_id = $1`, longest)
	recordingsViewExec(t, tx, `UPDATE recording_groups SET primary_activity_id = $2, primary_choice = 'user' WHERE user_id = $1`, user, first)
	checkCountingSQL(t, tx, `SELECT NOT in_totals AND NOT in_load AND NOT in_records AND in_segments
		AND in_places AND NOT in_heatmap AND in_gear FROM skadia_counted_activities WHERE activity_id = $1`, first)
	checkCountingSQL(t, tx, `SELECT array_agg(activity_id ORDER BY id) = ARRAY[$2, $3]::uuid[]
		FROM counting_companion_changes WHERE user_id = $1`, user, longer, longest)
}

func TestMigration_AutomaticPrimaryCounting_VirtualAndRestore(t *testing.T) {
	for _, restore := range []bool{false, true} {
		tx := recordingsViewTx(t)
		user := recordingsViewUser(t, tx)
		virtual := recordingsViewActivity(t, tx, user, nil)
		outdoor := recordingsViewActivity(t, tx, user, nil)
		recordingsViewExec(t, tx, `UPDATE activities SET is_virtual = true, exclude_from_places = true WHERE id = $1`, virtual)
		recordingsViewExec(t, tx, `UPDATE activities SET ended_at = started_at + interval '2 hours' WHERE id = $1`, outdoor)
		if restore {
			recordingsViewExec(t, tx, `SET LOCAL skadia.restore_counting = 'true'`)
		}
		automaticCountingGroup(t, tx, user)(virtual, outdoor)
		checkCountingSQL(t, tx, `SELECT in_heatmap AND in_places = $2 FROM skadia_counted_activities WHERE activity_id = $1`, outdoor, restore)
		checkCountingSQL(t, tx, `SELECT count(*) = CASE WHEN $2 THEN 0 ELSE 1 END
			FROM counting_companion_changes WHERE user_id = $1`, user, restore)
	}
}

func TestMigration_AutomaticPrimaryCounting_RestrictedWriter(t *testing.T) {
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	other := recordingsViewUser(t, tx)
	foreign := recordingsViewActivity(t, tx, other, nil)
	first, next := recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_segments = true WHERE id IN ($1, $2)`, first, next)
	recordingsViewExec(t, tx, `UPDATE activities SET ended_at = started_at + interval '1 hour' WHERE id = $1`, first)
	automaticCountingGroup(t, tx, user)(first, next)
	// Both recordings already exclude segments. No companion file has changed.
	checkCountingSQL(t, tx, `SELECT NOT EXISTS (SELECT FROM counting_companion_changes WHERE user_id = $1)`, user)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_gear = true WHERE id = $1`, first)
	countingRole(t, tx, "skadia_request", user)
	const choose = `UPDATE recording_groups SET primary_activity_id = $2 WHERE primary_activity_id = $1`
	recordingsViewExec(t, tx, `SAVEPOINT foreign_primary`)
	if _, err := tx.Exec(t.Context(), choose, first, foreign); err == nil {
		t.Fatal("request accepted another account's primary")
	}
	recordingsViewExec(t, tx, `ROLLBACK TO SAVEPOINT foreign_primary`)
	recordingsViewExec(t, tx, choose, first, next)
	recordingsViewExec(t, tx, `RESET ROLE`)
	checkCountingSQL(t, tx, `SELECT exclude_from_gear AND exclude_from_segments FROM activities WHERE id = $1`, next)
	checkCountingSQL(t, tx, `SELECT count(*) = 1 AND bool_and(user_id = $1 AND activity_id = $2)
		FROM counting_companion_changes WHERE user_id IN ($1, $3)`, user, next, other)
	checkCountingSQL(t, tx, `SELECT relrowsecurity FROM pg_class WHERE oid = 'public.counting_companion_changes'::regclass`)
	for _, role := range []string{"skadia_request", "skadia_readonly", "skadia_sql_agent", "skadia_tiles"} {
		checkCountingSQL(t, tx, `SELECT NOT has_table_privilege(r, 'public.counting_companion_changes',
			'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
			AND NOT has_sequence_privilege(r, 'public.counting_companion_changes_id_seq', 'SELECT,UPDATE,USAGE')
			AND NOT has_function_privilege(r, 'public.counting_on_automatic_primary()', 'EXECUTE')
			FROM public.skadia_db_role($1) r`, role)
	}
}

func TestMigration_AutomaticPrimaryCounting_LockOrder(t *testing.T) {
	pool := migrationTestPool(t)
	setup := recordingsViewTx(t)
	user := recordingsViewUser(t, setup)
	var ids []string
	for range 3 {
		ids = append(ids, recordingsViewActivity(t, setup, user, nil))
	}
	slices.Sort(ids)
	if err := setup.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })

	// Tag edits hold the lowest ID, an ordinary member. While the switch
	// waits there, the edit must still be able to lock both primaries.
	tags, change := recordingsViewTx(t), recordingsViewTx(t)
	recordingsViewExec(t, tags, `SELECT id FROM activities WHERE id = $1 FOR NO KEY UPDATE`, ids[0])
	recordingsViewExec(t, change, `WITH grp AS (
		INSERT INTO recording_groups (user_id, primary_activity_id) VALUES ($1, $2) RETURNING id
	) INSERT INTO recording_group_members (group_id, activity_id)
		SELECT grp.id, m.id FROM grp, unnest($3::uuid[]) m(id)`, user, ids[2], ids)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	blocker, waiter := int32(tags.Conn().PgConn().PID()), int32(change.Conn().PgConn().PID())
	go func() {
		_, err := change.Exec(ctx, `UPDATE recording_groups SET primary_activity_id = $2 WHERE user_id = $1`, user, ids[1])
		done <- err
	}()
	defer func() {
		_ = tags.Rollback(context.Background())
		if err := <-done; err != nil {
			t.Errorf("switch primary: %v", err)
		}
	}()
	for {
		var blocked bool
		if err := tags.QueryRow(ctx, `SELECT $1 = ANY(pg_blocking_pids($2))`, blocker, waiter).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	recordingsViewExec(t, tags, `SELECT id FROM activities WHERE id IN ($1, $2) ORDER BY id FOR NO KEY UPDATE NOWAIT`, ids[1], ids[2])
}
