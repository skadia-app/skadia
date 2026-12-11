package migrations_test

import (
	"context"
	"testing"
)

// TestMigration_TaskEnginePgCron_DownUpRoundtrip applies down and up inside a
// rolled-back transaction. Without pg_cron both are no-ops; with pg_cron the
// down re-registers both cleanup jobs and the up removes them again.
func TestMigration_TaskEnginePgCron_DownUpRoundtrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "task_engine_pg_cron")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	var hasCron bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_cron')`).Scan(&hasCron); err != nil {
		t.Fatalf("check pg_cron: %v", err)
	}
	countJobs := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM cron.job WHERE jobname IN ('gear_idemp_gc', 'api_idemp_gc')`).Scan(&n); err != nil {
			t.Fatalf("count cron jobs: %v", err)
		}
		return n
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	if hasCron {
		if n := countJobs(); n != 2 {
			t.Fatalf("cron jobs after down = %d, want 2", n)
		}
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}
	if hasCron {
		if n := countJobs(); n != 0 {
			t.Fatalf("cron jobs after up = %d, want 0", n)
		}
	}
	// Idempotent: a second up must not fail when nothing is registered.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("second up.sql failed: %v", err)
	}
}
