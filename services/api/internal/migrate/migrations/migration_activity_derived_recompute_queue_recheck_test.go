package migrations_test

// Integration tests for the re-check columns of
// activity_derived_recompute_queue.
//
// Requires TEST_DATABASE_URL pointing at a fully migrated test database.
// Every test runs inside one transaction that is rolled back.

import (
	"os"
	"path/filepath"
	"testing"
)

func readMigrationDerivedRecomputeQueueRecheckSQL(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	read := func(pattern string) string {
		t.Helper()
		m, err := filepath.Glob(pattern)
		if err != nil || len(m) != 1 {
			t.Fatalf("locate %s: %v (matches %v)", pattern, err, m)
		}
		b, err := os.ReadFile(m[0])
		if err != nil {
			t.Fatalf("read %s: %v", m[0], err)
		}
		return string(b)
	}
	return read("*_activity_derived_recompute_queue_recheck.up.sql"), read("*_activity_derived_recompute_queue_recheck.down.sql")
}

func TestMigration_DerivedRecomputeQueueRecheck_DefaultsAndCheck(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)

	// A row written the old way asks for the derived recompute only.
	if _, err := tx.Exec(ctx, `INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)`,
		f.activityA, f.userA); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var recheck, derived bool
	if err := tx.QueryRow(ctx, `
		SELECT recheck_totals, recompute_derived FROM activity_derived_recompute_queue WHERE activity_id = $1`,
		f.activityA).Scan(&recheck, &derived); err != nil {
		t.Fatalf("read: %v", err)
	}
	if recheck || !derived {
		t.Errorf("defaults: recheck_totals=%v recompute_derived=%v, want false true", recheck, derived)
	}

	// A row must ask for something.
	execFailsInSavepoint(t, ctx, tx, "empty request", "activity_derived_recompute_queue_work",
		`UPDATE activity_derived_recompute_queue SET recompute_derived = false WHERE activity_id = $1`, f.activityA)
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_derived_recompute_queue (activity_id, user_id, recheck_totals, recompute_derived)
		VALUES ($1, $2, true, false)`, f.activityB, f.userB); err != nil {
		t.Fatalf("insert re-check only: %v", err)
	}
}

func TestMigration_DerivedRecomputeQueueRecheck_DownUp(t *testing.T) {
	upSQL, downSQL := readMigrationDerivedRecomputeQueueRecheckSQL(t)
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_derived_recompute_queue (activity_id, user_id, recheck_totals, recompute_derived)
		VALUES ($1, $2, true, false), ($3, $4, true, true)`,
		f.activityA, f.userA, f.activityB, f.userB); err != nil {
		t.Fatalf("insert: %v", err)
	}
	columns := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'activity_derived_recompute_queue'
			  AND column_name IN ('recheck_totals', 'recompute_derived')`).Scan(&n); err != nil {
			t.Fatalf("columns: %v", err)
		}
		return n
	}
	if columns() != 2 {
		t.Fatal("columns missing before down; is the test DB migrated?")
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	if columns() != 0 {
		t.Error("columns still exist after down")
	}
	// The re-check-only row is gone; the one with a derived request stays.
	if n := countDerivedQueue(t, ctx, tx, "user_id = $1", f.userA); n != 0 {
		t.Errorf("re-check-only rows after down = %d, want 0", n)
	}
	if n := countDerivedQueue(t, ctx, tx, "user_id = $1", f.userB); n != 1 {
		t.Errorf("derived rows after down = %d, want 1", n)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	if columns() != 2 {
		t.Error("columns missing after re-applied up")
	}
}
