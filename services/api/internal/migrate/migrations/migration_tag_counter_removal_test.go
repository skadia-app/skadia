package migrations_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// tagCounterFixture is an account with the four modifier tags, one own tag and
// two activities.
type tagCounterFixture struct {
	user, tag, indoor, first, second string
}

func newTagCounterFixture(t *testing.T, tx pgx.Tx) tagCounterFixture {
	t.Helper()
	ctx := t.Context()
	f := tagCounterFixture{user: insertTagSystemCodesUserTx(t, ctx, tx, "counter_"), tag: uuid.NewString()}
	for code, name := range map[string]string{
		"is_indoor": "Indoor", "is_commute": "Pendeln", "is_virtual": "virtuell", "is_electric": "E-Bike",
	} {
		var id string
		if err := tx.QueryRow(ctx, `SELECT skadia_ensure_system_tag($1, $2, $3, '#6366F1', '#FFFFFF', 'system', '')`,
			f.user, code, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if code == "is_indoor" {
			f.indoor = id
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO tags (id, user_id, name, color) VALUES ($1, $2, 'Test tag', '#ffffff')`, f.tag, f.user); err != nil {
		t.Fatal(err)
	}
	for _, id := range []*string{&f.first, &f.second} {
		*id = uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO activities (id, user_id, title, sport_type, started_at)
			VALUES ($1, $2, 'counter', 'running', now())`, *id, f.user); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func assignTestTag(t *testing.T, tx pgx.Tx, activity, tag string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, activity, tag); err != nil {
		t.Fatal(err)
	}
}

func TestMigration_TagCounterRemoval_RoundTrip(t *testing.T) {
	ctx, tx := beginMigrationTx(t)
	up, down := migrationSQLFilesByTopic(t, "tag_counter_removal")
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	wantCounter := func(step, tag string, want int) {
		t.Helper()
		if got := storedTagCounter(t, ctx, tx, tag); got != want {
			t.Errorf("%s: activity_count = %d, want %d", step, got, want)
		}
	}
	a, b := newTagCounterFixture(t, tx), newTagCounterFixture(t, tx)
	assignTestTag(t, tx, a.first, a.tag)
	assignTestTag(t, tx, a.second, a.tag)
	assignTestTag(t, tx, b.first, b.tag)
	wantCounter("without triggers", a.tag, 0)

	exec(down)
	wantCounter("recount of the first account", a.tag, 2)
	wantCounter("recount of the second account", b.tag, 1)
	assignTestTag(t, tx, b.second, b.tag)
	wantCounter("restored insert trigger", b.tag, 2)
	exec(`DELETE FROM activity_tags WHERE activity_id = '` + b.first + `' AND tag_id = '` + b.tag + `'`)
	wantCounter("restored delete trigger", b.tag, 1)
	exec(`UPDATE activity_tags SET tag_id = '` + b.indoor + `' WHERE activity_id = '` + b.second + `'`)
	wantCounter("restored update trigger, old tag", b.tag, 0)
	wantCounter("restored update trigger, new tag", b.indoor, 1)

	exec(up)
	exec(`DELETE FROM activity_tags WHERE tag_id = '` + a.tag + `'`)
	wantCounter("removed again", a.tag, 2)
	var left int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM pg_proc WHERE proname = 'trg_update_tag_activity_count')
		     + (SELECT count(*) FROM pg_proc WHERE prosrc LIKE '%activity_count%' AND prosrc LIKE '%UPDATE tags%')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d functions still write the stored counter, want none", left)
	}
}

// TestMigration_TagCounterRemoval_RequestRoleLocks covers the triggers that lock
// the modifier tags as the caller. The request role may do so only through its
// right to update the column activity_count, although nothing writes it anymore.
func TestMigration_TagCounterRemoval_RequestRoleLocks(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"flag change", `UPDATE activities SET is_indoor = true WHERE id = $1`},
		{"removal", `DELETE FROM activity_tags WHERE activity_id = $1`},
	} {
		for _, granted := range []bool{true, false} {
			name := tc.name + " without the grant"
			if granted {
				name = tc.name
			}
			t.Run(name, func(t *testing.T) {
				ctx, tx := beginMigrationTx(t)
				f := newTagCounterFixture(t, tx)
				if tc.name == "removal" {
					if _, err := tx.Exec(ctx, `UPDATE activities SET is_indoor = true WHERE id = $1`, f.first); err != nil {
						t.Fatal(err)
					}
				}
				if !granted {
					if _, err := tx.Exec(ctx, `DO $$ BEGIN EXECUTE format('REVOKE UPDATE (activity_count) ON public.tags FROM %I',
						public.skadia_db_role('skadia_request')); END $$`); err != nil {
						t.Fatal(err)
					}
				}
				testdb.SetRequestAccount(t, tx, f.user)
				_, err := tx.Exec(ctx, tc.sql, f.first)
				if granted {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
					t.Fatalf("error = %v, want a missing privilege", err)
				}
			})
		}
	}
}
