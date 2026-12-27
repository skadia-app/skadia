package migrations_test

import "testing"

func TestMigration_ActivitySportChanges_DownUp(t *testing.T) {
	ctx := t.Context()
	up, down := migrationSQLFilesByTopic(t, "activity_sport_changes")
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var gone bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.activity_sport_changes') IS NULL`).Scan(&gone); err != nil || !gone {
		t.Fatalf("down: gone=%v err=%v", gone, err)
	}
	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatal(err)
	}
	// The account rules themselves are checked with those of every other
	// activity table. Here only the roles that must not read count.
	var rls, noted, readable bool
	err = tx.QueryRow(ctx, `SELECT relrowsecurity,
   EXISTS (SELECT FROM skadia_previous_request_rls WHERE relation_name = 'activity_sport_changes' AND NOT was_enabled),
   EXISTS (SELECT FROM pg_roles WHERE rolname IN (
    skadia_db_role('skadia_readonly'), skadia_db_role('skadia_sql_agent'), skadia_db_role('skadia_tiles'))
   AND has_table_privilege(rolname, 'public.activity_sport_changes', 'SELECT,INSERT,UPDATE,DELETE'))
   FROM pg_class WHERE oid = 'public.activity_sport_changes'::regclass`).Scan(&rls, &noted, &readable)
	if err != nil || !rls || !noted || readable {
		t.Fatalf("up: rls=%v noted=%v access=%v err=%v", rls, noted, readable, err)
	}
}
