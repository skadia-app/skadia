package migrations_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_WorkshopTakeoverChecks(t *testing.T) {
	ctx := t.Context()
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	rejects := func(sql string, args ...any) {
		t.Helper()
		run("SAVEPOINT rejected")
		if _, err := tx.Exec(ctx, sql, args...); err == nil {
			t.Fatalf("accepted %s", sql)
		}
		run("ROLLBACK TO rejected")
	}
	owner, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, other} {
		run("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", id, "takeover_"+id[:8], id+"@example.com")
		run("INSERT INTO workshop_accounts(user_id) VALUES($1)", id)
	}
	// A new account starts pending, so the sweep finds it.
	var pending int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM workshop_takeover_checks WHERE user_id IN ($1,$2) AND outcome='pending'", owner, other).Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("pending rows %d: %v", pending, err)
	}
	const insert = `INSERT INTO workshop_takeover_checks(user_id,outcome,next_attempt_at,reconciliation) VALUES($1,$2,$3,$4)
 ON CONFLICT (user_id) DO UPDATE SET outcome=excluded.outcome, next_attempt_at=excluded.next_attempt_at, reconciliation=excluded.reconciliation`
	run(insert, owner, "unbalanced", nil, nil)
	run(insert, other, "error", "2030-01-01T00:00:00Z", nil)
	rejects(insert, uuid.NewString(), "blocked", nil, nil)
	rejects("UPDATE workshop_takeover_checks SET outcome='unknown' WHERE user_id=$1", owner)
	rejects("UPDATE workshop_takeover_checks SET outcome='error' WHERE user_id=$1", owner)
	rejects("UPDATE workshop_takeover_checks SET outcome='activated' WHERE user_id=$1", owner)
	run("UPDATE workshop_takeover_checks SET outcome='failed' WHERE user_id=$1", owner)
	rejects("UPDATE workshop_takeover_checks SET outcome='failed' WHERE user_id=$1", other)
	run("UPDATE workshop_takeover_checks SET outcome='activated',reconciliation='{}' WHERE user_id=$1", owner)

	// An account switched without the sweep leaves the sweep's rows; the
	// row of an automatic switch stays.
	third := uuid.NewString()
	run("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", third, "takeover_"+third[:8], third+"@example.com")
	run("INSERT INTO workshop_accounts(user_id) VALUES($1)", third)
	run("UPDATE workshop_accounts SET taken_over_at=now() WHERE user_id IN ($1,$2)", owner, third)
	var open, activated int
	if err := tx.QueryRow(ctx, "SELECT count(*) FILTER (WHERE outcome<>'activated'), count(*) FILTER (WHERE outcome='activated') FROM workshop_takeover_checks WHERE user_id IN ($1,$2)", owner, third).Scan(&open, &activated); err != nil || open != 0 || activated != 1 {
		t.Fatalf("after switch: open %d activated %d: %v", open, activated, err)
	}
	run("UPDATE workshop_accounts SET taken_over_at=NULL WHERE user_id=$1", owner)

	// One notice per archive and reason.
	const notice = "INSERT INTO workshop_restore_notices(user_id,archive,reason) VALUES($1,$2,$3)"
	run(notice, owner, "archive-a", "history_differs")
	rejects(notice, owner, "archive-a", "history_differs")
	rejects(notice, owner, "archive-b", "unknown")
	run(notice, other, "archive-a", "history_differs")

	// Recording an outcome is not a change of the workshop data.
	var revision int
	if err := tx.QueryRow(ctx, "SELECT revision FROM workshop_accounts WHERE user_id=$1", owner).Scan(&revision); err != nil || revision != 0 {
		t.Fatalf("revision %d: %v", revision, err)
	}

	// The test login bypasses row security; check the policy as a plain role.
	role := "workshop_takeover_probe_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	run("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	run("GRANT SELECT, INSERT ON workshop_takeover_checks, workshop_restore_notices TO " + role)
	run("SELECT set_config('app.current_user_id',$1,true)", owner)
	run("SET LOCAL ROLE " + role)
	var visible int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM workshop_takeover_checks").Scan(&visible); err != nil || visible != 1 {
		t.Fatalf("visible rows %d: %v", visible, err)
	}
	rejects(insert, other, "blocked", nil, nil)
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM workshop_restore_notices").Scan(&visible); err != nil || visible != 1 {
		t.Fatalf("visible notices %d: %v", visible, err)
	}
	rejects(notice, other, "archive-c", "history_differs")
	run("RESET ROLE")

	run("DELETE FROM users WHERE id=$1", owner)
	if err := tx.QueryRow(ctx, "SELECT (SELECT count(*) FROM workshop_takeover_checks WHERE user_id=$1)+(SELECT count(*) FROM workshop_restore_notices WHERE user_id=$1)", owner).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("rows after account deletion %d: %v", visible, err)
	}
	run(readMigrationSQL(t, "*_workshop_takeover_checks.down.sql"))
	run(readMigrationSQL(t, "*_workshop_takeover_checks.up.sql"))
}
