package migrations_test

// Integration tests for the fair-claim and crash-protection columns of
// background_jobs.
//
// Requires TEST_DATABASE_URL pointing at a fully migrated test database.
// Every test runs inside one transaction that is rolled back.

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
)

func readMigrationBackgroundJobsLeaseClaimsSQL(t *testing.T) (upSQL, downSQL string) {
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
	return read("*_background_jobs_lease_claims.up.sql"), read("*_background_jobs_lease_claims.down.sql")
}

func leaseClaimsSchema(t *testing.T, ctx context.Context, tx pgx.Tx) (columns int, claimIndex, oldIndex bool) {
	t.Helper()
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'background_jobs'
		  AND column_name IN ('lease_queued_at', 'lease_claims', 'lease_item')`).Scan(&columns); err != nil {
		t.Fatalf("columns: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT to_regclass('public.background_jobs_lease_claim') IS NOT NULL,
		       to_regclass('public.background_jobs_lease') IS NOT NULL`).Scan(&claimIndex, &oldIndex); err != nil {
		t.Fatalf("indexes: %v", err)
	}
	return columns, claimIndex, oldIndex
}

func TestMigration_BackgroundJobsLeaseClaims_DownUp(t *testing.T) {
	upSQL, downSQL := readMigrationBackgroundJobsLeaseClaimsSQL(t)
	ctx, tx := beginDerivedQueueTx(t)
	if c, claim, old := leaseClaimsSchema(t, ctx, tx); c != 3 || !claim || old {
		t.Fatalf("migrated schema: columns %d claim index %v old index %v; is the test DB migrated?", c, claim, old)
	}
	// Existing rows count no claim.
	var def string
	var nullable string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(column_default, ''), is_nullable
		FROM information_schema.columns WHERE table_name = 'background_jobs' AND column_name = 'lease_claims'`).Scan(&def, &nullable); err != nil {
		t.Fatalf("lease_claims: %v", err)
	}
	if def != "0" || nullable != "NO" {
		t.Fatalf("lease_claims default %q nullable %s, want 0 NO", def, nullable)
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	if c, claim, old := leaseClaimsSchema(t, ctx, tx); c != 0 || claim || !old {
		t.Fatalf("after down: columns %d claim index %v old index %v", c, claim, old)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	if c, claim, old := leaseClaimsSchema(t, ctx, tx); c != 3 || !claim || old {
		t.Fatalf("after up: columns %d claim index %v old index %v", c, claim, old)
	}
}
