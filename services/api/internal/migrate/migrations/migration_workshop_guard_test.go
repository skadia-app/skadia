package migrations_test

import "testing"

func TestMigration_WorkshopGuard_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []struct {
		direction string
		triggers  int
	}{
		{"down", 0}, {"up", 8},
	} {
		if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_guard."+step.direction+".sql")); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname='workshop_guard'`).Scan(&n); err != nil || n != step.triggers {
			t.Fatalf("%s triggers: %d %v", step.direction, n, err)
		}
	}
}
