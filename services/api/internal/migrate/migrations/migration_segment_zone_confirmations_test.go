package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readSegmentZoneConfirmationsMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_segment_zone_confirmations." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func segmentConfirmationColumnCount(t *testing.T, ctx context.Context, tx pgx.Tx, schema string) int {
	t.Helper()
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = 'segments'
		  AND column_name LIKE 'source\_activity\_publish\_confirmed%'`, schema).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// Both directions run only against a minimal, synthetic schema in a transaction.
func TestMigration_SegmentZoneConfirmations_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	schema := "zone_confirm_" + uuid.NewString()[:8]
	up, down := readSegmentZoneConfirmationsMigration(t, "up"), readSegmentZoneConfirmationsMigration(t, "down")
	for _, sql := range []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE users (id uuid PRIMARY KEY)`,
		`CREATE TABLE segments (id uuid PRIMARY KEY, visibility text NOT NULL)`,
		`CREATE TABLE segment_versions (id uuid PRIMARY KEY, segment_id uuid REFERENCES segments(id) ON DELETE CASCADE)`,
		down, // the state before this migration: the columns on segments
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	userID, segmentID, versionID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users VALUES ($1)`, []any{userID}},
		{`INSERT INTO segments (id, visibility, source_activity_publish_confirmed_at, source_activity_publish_confirmed_by)
		  VALUES ($1, 'public', now(), $2)`, []any{segmentID, userID}},
		{`INSERT INTO segment_versions VALUES ($1, $2)`, []any{versionID, segmentID}},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	if got := segmentConfirmationColumnCount(t, ctx, tx, schema); got != 3 {
		t.Fatalf("confirmation columns before the migration = %d, want 3", got)
	}

	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := segmentConfirmationColumnCount(t, ctx, tx, schema); got != 0 {
		t.Fatalf("confirmation columns after the migration = %d, want 0", got)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO segment_zone_confirmations (segment_id, segment_version_id, confirmed_by) VALUES ($1, $2, $3)`,
		segmentID, versionID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var visibility string
	var confirmations int
	if err := tx.QueryRow(ctx, `SELECT visibility, (SELECT count(*) FROM segment_zone_confirmations) FROM segments`).Scan(&visibility, &confirmations); err != nil {
		t.Fatal(err)
	}
	if visibility != "public" || confirmations != 0 {
		t.Fatalf("visibility = %s, confirmations = %d, want public and 0", visibility, confirmations)
	}
}

func TestMigration_SegmentZoneConfirmations_OnlyTheTableOwnerReads(t *testing.T) {
	checkOnlyTheTableOwnerReads(t, "segment_zone_confirmations")
}

func checkOnlyTheTableOwnerReads(t *testing.T, table string) {
	t.Helper()
	pool := migrationTestPool(t)
	for _, role := range []string{"skadia_readonly", "skadia_sql_agent", "skadia_request"} {
		var allowed bool
		if err := pool.QueryRow(t.Context(), `
			SELECT has_table_privilege(public.skadia_db_role($1), 'public.' || $2, 'SELECT, INSERT, UPDATE, DELETE')`, role, table).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		if allowed {
			t.Errorf("%s may access %s", role, table)
		}
	}
}
