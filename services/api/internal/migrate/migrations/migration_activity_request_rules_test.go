package migrations_test

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_ActivityRequestRules_RoundTrip(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	up, down := migrationSQLFilesByTopic(t, "activity_request_rules")
	// Exercise an upgrade with existing rows without committing cluster DDL.
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(down)
	var restored bool
	if err := tx.QueryRow(ctx, `
        SELECT NOT EXISTS (SELECT FROM pg_roles WHERE rolname=public.skadia_db_role('skadia_request'))
           AND to_regprocedure('public.skadia_request_policy(regclass,boolean,boolean)') IS NULL
           AND NOT (SELECT prosecdef FROM pg_proc WHERE oid='public.invalidate_fusion_cache()'::regprocedure)
           AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.activities'::regclass)
           AND NOT (SELECT relrowsecurity FROM pg_class WHERE oid='public.activity_events'::regclass)`).Scan(&restored); err != nil || !restored {
		t.Fatalf("restore pre-upgrade state: %v, %v", restored, err)
	}
	var uid string
	if err := tx.QueryRow(ctx, `
        WITH u AS (INSERT INTO users(username) VALUES(gen_random_uuid()::text) RETURNING id)
        INSERT INTO activities(user_id,sport_type,started_at) SELECT id,'running',now() FROM u RETURNING user_id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	exec(up)
	testdb.SetRequestAccount(t, tx, uid)
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM activities").Scan(&count); err != nil || count != 1 {
		t.Fatalf("upgraded rows: %d, %v", count, err)
	}
}
