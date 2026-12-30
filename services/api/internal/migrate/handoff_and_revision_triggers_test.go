package migrate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// boundTx opens a transaction with two accounts, gear and an activity each.
// as runs statements with the rights of one account role and returns to
// the owner. Everything is rolled back.
func boundTx(t *testing.T) (tx pgx.Tx, owner, other string, as func(role, account string, fn func(pgx.Tx) error) error) {
	t.Helper()
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	owner, other = uuid.NewString(), uuid.NewString()
	execRuleSQL(t, tx, `INSERT INTO users (id,username,registration_source) SELECT id,id::text,'test' FROM unnest($1::uuid[]) id`, []string{owner, other})
	execRuleSQL(t, tx, `INSERT INTO gear (id,user_id,name,type,scope) SELECT id,id,'bike','bike','bike' FROM unnest($1::uuid[]) id`, []string{owner, other})
	execRuleSQL(t, tx, `INSERT INTO activities (id,user_id,sport_type,started_at,rule_unavailable_sources)
        SELECT id,id,'cycling',now(),'{gear,processing}' FROM unnest($1::uuid[]) id`, []string{owner, other})
	as = func(role, account string, fn func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			if _, err := sp.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),
                set_config('search_path','skadia_account, public, pg_temp',true),
                set_config('role',skadia_db_role($2)::text,true)`, account, role); err != nil {
				return err
			}
			if err := fn(sp); err != nil {
				return err
			}
			_, err := sp.Exec(ctx, "RESET ROLE; RESET search_path")
			return err
		})
	}
	return tx, owner, other, as
}

func refused(err error) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pg.Code == "42501"
}

// The handoff fields of an activity follow its gear assignments also for a
// writer without any right on them.
func TestMigration_HandoffAndRevisionTriggers_Handoff(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	execRuleSQL(t, tx, `DO $$ DECLARE r name := skadia_db_role('skadia_tool_rw'); BEGIN
        EXECUTE format('REVOKE UPDATE ON public.activities FROM %I', r);
        EXECUTE format('GRANT UPDATE (title) ON public.activities TO %I', r);
    END $$`)
	const assign = `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$1,$1,'primary','user')`
	if err := as("skadia_tool_rw", owner, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `UPDATE activities SET rule_pending_gear_ids='{}' WHERE id=$1`, owner)
		return err
	}); !refused(err) {
		t.Fatalf("writer reached the handoff fields: %v", err)
	}
	if err := as("skadia_tool_rw", owner, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, assign, owner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var sources, pending []string
	if err := tx.QueryRow(ctx, `SELECT rule_unavailable_sources, rule_pending_gear_ids::text[] FROM activities WHERE id=$1`, owner).Scan(&sources, &pending); err != nil ||
		!slices.Equal(sources, []string{"processing"}) || !slices.Equal(pending, []string{owner}) {
		t.Fatalf("sources=%v pending=%v: %v", sources, pending, err)
	}

	// The row rules and the ownership check already keep another account's
	// assignment away. The function does not rely on them.
	execRuleSQL(t, tx, `ALTER TABLE activity_gear_assignments DISABLE ROW LEVEL SECURITY;
        ALTER TABLE activity_gear_assignments DISABLE TRIGGER trg_activity_gear_assignments_user_match`)
	for _, role := range []string{"skadia_account", "skadia_tool_rw"} {
		if err := as(role, owner, func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, assign, other)
			return err
		}); !refused(err) {
			t.Errorf("%s registered an assignment of another account: %v", role, err)
		}
	}
	if err := tx.QueryRow(ctx, `SELECT rule_unavailable_sources FROM activities WHERE id=$1`, other).Scan(&sources); err != nil || !slices.Contains(sources, "gear") {
		t.Fatalf("other account: %v, %v", sources, err)
	}
	// Work without an account role, such as an import, is not bound to one.
	execRuleSQL(t, tx, assign, other)
	if err := tx.QueryRow(ctx, `SELECT rule_unavailable_sources FROM activities WHERE id=$1`, other).Scan(&sources); err != nil || slices.Contains(sources, "gear") {
		t.Fatalf("unbound work: %v, %v", sources, err)
	}
	if _, err := tx.Exec(ctx, "SELECT public.register_import_gear_assignment()"); err == nil {
		t.Fatal("trigger function ran as a plain call")
	}
}

// A zone published by the assistant raises the revision once. Other writers
// keep raising it themselves.
func TestMigration_HandoffAndRevisionTriggers_Revision(t *testing.T) {
	tx, owner, _, as := boundTx(t)
	ctx := t.Context()
	execRuleSQL(t, tx, `INSERT INTO workshop_accounts (user_id, taken_over_at) VALUES ($1, now())
        ON CONFLICT (user_id) DO UPDATE SET taken_over_at=EXCLUDED.taken_over_at`, owner)
	execRuleSQL(t, tx, `INSERT INTO workshop_takeover_checks (user_id, outcome) VALUES ($1,'pending')
        ON CONFLICT (user_id) DO UPDATE SET outcome='pending'`, owner)
	revision := func() (n int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT revision FROM workshop_accounts WHERE user_id=$1`, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	start := revision()
	for i, zone := range []string{"Europe/Zurich", "Europe/Zurich"} {
		var returned int64
		if err := as("skadia_tool_rw", owner, func(sp pgx.Tx) error {
			return sp.QueryRow(ctx, `UPDATE workshop_accounts SET zone=$2 WHERE user_id=$1 RETURNING revision`, owner, zone).Scan(&returned)
		}); err != nil || returned != start+int64(i)+1 || revision() != returned {
			t.Fatalf("zone %d: returned %d, stored %d, start %d: %v", i, returned, revision(), start, err)
		}
	}
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM workshop_takeover_checks WHERE user_id=$1 AND outcome<>'activated'`, owner).Scan(&open); err != nil || open != 0 {
		t.Fatalf("takeover checks left open: %d, %v", open, err)
	}
	start = revision()
	execRuleSQL(t, tx, `UPDATE workshop_accounts SET zone='UTC', revision=revision+1 WHERE user_id=$1`, owner)
	if err := as("skadia_account", owner, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `UPDATE workshop_accounts SET zone='Europe/Zurich', revision=revision+1 WHERE user_id=$1`, owner)
		return err
	}); err != nil || revision() != start+2 {
		t.Fatalf("own revision: %d after %d: %v", revision(), start, err)
	}
	execRuleSQL(t, tx, `UPDATE workshop_accounts SET zone='UTC' WHERE user_id=$1`, owner)
	if revision() != start+2 {
		t.Fatalf("a writer without the assistant's role got a revision: %d after %d", revision(), start)
	}
}

// A changed or disabled trigger shows up in the comparison of installed rights.
func TestMigration_HandoffAndRevisionTriggers_Compared(t *testing.T) {
	tx, _, _, _ := boundTx(t)
	differing := func() (rels []string) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `SELECT ARRAY(SELECT rel FROM skadia_rules.applied JOIN skadia_rules.class c USING(rel)
            WHERE actual<>skadia_rules.actual(c) ORDER BY rel)`).Scan(&rels); err != nil {
			t.Fatal(err)
		}
		return rels
	}
	if got := differing(); len(got) != 0 {
		t.Fatalf("installed rights differ before any change: %v", got)
	}
	execRuleSQL(t, tx, `ALTER TABLE workshop_accounts DISABLE TRIGGER workshop_zone_revision;
        ALTER FUNCTION public.register_import_gear_assignment() SECURITY INVOKER`)
	if got := differing(); !slices.Equal(got, []string{"activity_gear_assignments", "workshop_accounts"}) {
		t.Fatalf("changed triggers were not noticed: %v", got)
	}
}
