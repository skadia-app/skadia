package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func readUserPurgeClaimMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_user_purge_claim." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Both directions run only against a minimal, synthetic schema in a transaction.
// No existing account data or application table is altered.
func TestMigration_UserPurgeClaim_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	schema := "purge_claim_" + uuid.NewString()[:8]
	for _, sql := range []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE users (id uuid PRIMARY KEY, deleted_at timestamptz, is_active boolean NOT NULL DEFAULT true)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	up, down := readUserPurgeClaimMigration(t, "up"), readUserPurgeClaimMigration(t, "down")
	for _, sql := range []string{up, down, up} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id, deleted_at, is_active, purge_started_at) VALUES ($1, NOW(), false, NOW())`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT before_down`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, down); err == nil {
		t.Fatal("down migration discarded an irreversible claim")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_down`); err != nil {
		t.Fatal(err)
	}
	// Verify the guard is still present after the refused downgrade.
	if _, err := tx.Exec(ctx, `SAVEPOINT before_restore`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET deleted_at=NULL, is_active=true WHERE id=$1`, id); err == nil {
		t.Fatal("claimed account was restored")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_restore`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
}
