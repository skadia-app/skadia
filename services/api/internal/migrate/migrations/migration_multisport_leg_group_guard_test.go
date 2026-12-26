package migrations_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_MultisportLegGroupGuard_RejectsAtCommit(t *testing.T) {
	setup := func(t *testing.T) (tx pgx.Tx, group, leg, parent, member string) {
		tx = recordingsViewTx(t)
		user := recordingsViewUser(t, tx)
		parent = recordingsViewActivity(t, tx, user, nil)
		leg = recordingsViewActivity(t, tx, user, &parent)
		member = recordingsViewActivity(t, tx, user, nil)
		second := recordingsViewActivity(t, tx, user, nil)
		group = uuid.NewString()
		recordingsViewExec(t, tx, `INSERT INTO recording_groups (id, user_id, sport_type) VALUES ($1, $2, 'cycling')`, group, user)
		recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2), ($1, $3)`, group, member, second)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL DEFERRED`)
		return tx, group, leg, parent, member
	}
	assertRejected := func(t *testing.T, tx pgx.Tx) {
		t.Helper()
		_, err := tx.Exec(t.Context(), `SET CONSTRAINTS ALL IMMEDIATE`)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.ConstraintName != "multisport_leg_not_in_recording_group" {
			t.Fatalf("check at commit = %v, want a rejection", err)
		}
	}
	t.Run("leg becomes a member", func(t *testing.T) {
		tx, group, leg, _, _ := setup(t)
		recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`, group, leg)
		assertRejected(t, tx)
	})
	t.Run("member becomes a leg", func(t *testing.T) {
		tx, _, _, parent, member := setup(t)
		recordingsViewExec(t, tx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, member)
		assertRejected(t, tx)
	})
	t.Run("fusion source stays a member", func(t *testing.T) {
		tx, _, _, merged, member := setup(t)
		// A merge inside a group keeps its sources as members this way.
		recordingsViewExec(t, tx, `SET LOCAL skadia.skip_rgm_cleanup = 'true'`)
		recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			SELECT $1, id, 'gps', user_id FROM activities WHERE id = $2`, merged, member)
		recordingsViewExec(t, tx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged, member)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
		var isMember bool
		if err := tx.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM recording_group_members WHERE activity_id = $1)`,
			member).Scan(&isMember); err != nil || !isMember {
			t.Fatalf("member = %v, err = %v; the source must still be in the group", isMember, err)
		}
	})
	t.Run("rows from before the guard can still change", func(t *testing.T) {
		tx, group, leg, parent, _ := setup(t)
		recordingsViewExec(t, tx, `SET LOCAL session_replication_role = replica`)
		recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`, group, leg)
		recordingsViewExec(t, tx, `SET LOCAL session_replication_role = origin`)
		recordingsViewExec(t, tx, `UPDATE activities SET title = 'renamed', parent_id = $1 WHERE id = $2`, parent, leg)
		recordingsViewExec(t, tx, `UPDATE recording_group_members SET is_fused = true WHERE activity_id = $1`, leg)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	})
	t.Run("member released in the same transaction", func(t *testing.T) {
		tx, group, _, parent, member := setup(t)
		recordingsViewExec(t, tx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, member)
		recordingsViewExec(t, tx, `DELETE FROM recording_group_members WHERE group_id = $1 AND activity_id = $2`, group, member)
		recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	})
}

func TestMigration_MultisportLegGroupGuard_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "multisport_leg_group_guard")
	tx := recordingsViewTx(t)
	triggers := func() (n int) {
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM pg_trigger
			WHERE tgname IN ('trg_reject_leg_as_group_member', 'trg_reject_group_member_as_leg')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	recordingsViewExec(t, tx, down)
	if n := triggers(); n != 0 {
		t.Fatalf("%d triggers left after down", n)
	}
	recordingsViewExec(t, tx, up)
	if n := triggers(); n != 2 {
		t.Fatalf("%d triggers after up, want 2", n)
	}
}

// Two transactions that each see only their own half of the conflict: the
// second one must wait for the first and then find the committed half. The
// member is exchanged rather than added, because the trigger that settles a
// group after an INSERT locks its members itself and would hide a missing lock.
func TestMigration_MultisportLegGroupGuard_ConcurrentWriters(t *testing.T) {
	pool := testdb.OpenOwn(t)
	const makeLeg, join = "UPDATE activities SET parent_id = $1 WHERE id = $2", "UPDATE recording_group_members SET activity_id = $1 WHERE activity_id = $2"
	for _, legFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("leg first=%t", legFirst), func(t *testing.T) {
			var user, parent, member, replaced string
			if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
				user = recordingsViewUser(t, tx)
				parent, member = recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
				group := uuid.NewString()
				recordingsViewExec(t, tx, `INSERT INTO recording_groups (id, user_id, sport_type) VALUES ($1, $2, 'cycling')`, group, user)
				for range 3 {
					replaced = recordingsViewActivity(t, tx, user, nil)
					recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`, group, replaced)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })

			first, second := recordingsViewTx(t), recordingsViewTx(t)
			type write struct {
				sql  string
				args []any
			}
			leg, joined := write{makeLeg, []any{parent, member}}, write{join, []any{member, replaced}}
			earlier, later := leg, joined
			if !legFirst {
				earlier, later = joined, leg
			}
			recordingsViewExec(t, first, earlier.sql, earlier.args...)
			recordingsViewExec(t, first, `SET CONSTRAINTS ALL IMMEDIATE`)
			done := make(chan error, 1)
			go func() {
				_, err := second.Exec(t.Context(), later.sql, later.args...)
				if err == nil {
					err = second.Commit(t.Context())
				}
				done <- err
			}()
			for blocked, deadline := false, time.Now().Add(20*time.Second); !blocked; time.Sleep(10 * time.Millisecond) {
				if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`,
					int32(first.Conn().PgConn().PID())).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if time.Now().After(deadline) {
					t.Fatal("the second writer never waited")
				}
			}
			if err := first.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.ConstraintName != "multisport_leg_not_in_recording_group" {
				t.Fatalf("second writer = %v, want a rejection", err)
			}
		})
	}
}
