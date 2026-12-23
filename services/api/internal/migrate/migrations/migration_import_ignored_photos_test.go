package migrations_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_ImportIgnoredPhotos_RoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	schema := "ignored_photos_" + uuid.NewString()[:8]
	statements := []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE users (id uuid PRIMARY KEY)`,
	}
	for _, direction := range []string{"up", "down", "up"} {
		files, err := filepath.Glob("*_import_ignored_photos." + direction + ".sql")
		if err != nil || len(files) != 1 {
			t.Fatalf("migration files: %v, %v", files, err)
		}
		sql, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		statements = append(statements, string(sql))
	}
	statements = append(statements,
		`INSERT INTO users VALUES ('00000000-0000-4000-8000-000000000001')`,
		`INSERT INTO import_ignored_photos (user_id, file_hash) VALUES ('00000000-0000-4000-8000-000000000001', 'a1')`,
		`DELETE FROM users`)
	for _, sql := range statements {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM import_ignored_photos`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("entries of a deleted user = %d, error %v, want 0", left, err)
	}
}

func TestMigration_ImportIgnoredPhotos_OnlyTheTableOwnerReads(t *testing.T) {
	pool := migrationTestPool(t)
	for _, role := range []string{"skadia_readonly", "skadia_sql_agent", "skadia_request"} {
		var allowed bool
		if err := pool.QueryRow(t.Context(), `
			SELECT has_table_privilege(public.skadia_db_role($1), 'public.import_ignored_photos', 'SELECT, INSERT, UPDATE, DELETE')`, role).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		if allowed {
			t.Errorf("%s may access import_ignored_photos", role)
		}
	}
}
