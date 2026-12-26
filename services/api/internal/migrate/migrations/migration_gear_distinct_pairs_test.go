package migrations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_GearDistinctPairs(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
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
	rejected := func(name, sql string, args ...any) {
		t.Helper()
		run("SAVEPOINT invalid")
		if _, err := tx.Exec(ctx, sql, args...); err == nil {
			t.Fatalf("accepted %s", name)
		}
		run("ROLLBACK TO invalid")
	}
	count := func() (n int) {
		t.Helper()
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM gear_distinct_pairs").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	owner, other, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString()
	low, high := "00000000-0000-4000-8000-"+owner[24:], "ffffffff-ffff-4fff-8fff-"+owner[24:]
	for _, id := range []string{owner, other} {
		run("INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')", id, "pairs_"+id[:8], id+"@example.com")
	}
	run("INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Tour','bike','bike'),($3,$2,'Tour','bike','bike'),($4,$5,'Tour','bike','bike')", low, owner, high, foreign, other)

	const insert = "INSERT INTO gear_distinct_pairs(user_id,gear_a,gear_b) VALUES($1,$2,$3)"
	run(insert, owner, high, low)
	var a, b string
	if err := tx.QueryRow(ctx, "SELECT gear_a::text,gear_b::text FROM gear_distinct_pairs WHERE user_id=$1", owner).Scan(&a, &b); err != nil || a != low || b != high {
		t.Fatalf("stored pair %s %s: %v", a, b, err)
	}
	rejected("the pair in the other order", insert, owner, low, high)
	rejected("an item paired with itself", insert, owner, low, low)
	rejected("other owner's gear", insert, owner, low, foreign)

	var protected bool
	if err := tx.QueryRow(ctx, `SELECT relrowsecurity AND EXISTS(SELECT FROM pg_policies WHERE tablename='gear_distinct_pairs')
 FROM pg_class WHERE oid='gear_distinct_pairs'::regclass`).Scan(&protected); err != nil || !protected {
		t.Fatalf("row security %v: %v", protected, err)
	}
	before := count()
	run("DELETE FROM gear WHERE id=$1", low)
	if got := count(); got != before-1 {
		t.Fatalf("pairs after deleting an item = %d, want %d", got, before-1)
	}
	run(readMigrationSQL(t, "*_gear_distinct_pairs.down.sql"))
	run(readMigrationSQL(t, "*_gear_distinct_pairs.up.sql"))
}
