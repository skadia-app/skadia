package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// Down restores the stored counts, up removes them again.
func TestMigration_CollectionPublicCounts_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	read := func(direction string) string {
		t.Helper()
		files, err := filepath.Glob("*_collection_public_counts." + direction + ".sql")
		if err != nil || len(files) != 1 {
			t.Fatalf("migration files: %v, %v", files, err)
		}
		data, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	schema := "collection_counts_" + uuid.NewString()[:8]
	for _, sql := range []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE segments (id int PRIMARY KEY, visibility text)`,
		`CREATE TABLE route_course_publications (id int, course_segment_id int, retired_at timestamptz)`,
		`CREATE TABLE target_places (id int, visibility text, archived_at timestamptz)`,
		`CREATE TABLE target_regions (id int, visibility text, archived_at timestamptz)`,
		`CREATE TABLE target_collections (id int, visibility text, archived_at timestamptz)`,
		`CREATE TABLE target_collection_members (collection_id int, member_kind text, member_id int, role text, membership_visibility text, removed_at timestamptz)`,
		`CREATE TABLE target_collection_summary_projection (collection_id int PRIMARY KEY)`,
		`INSERT INTO segments VALUES (1, 'public'), (2, 'private'), (3, 'public')`,
		`INSERT INTO target_places VALUES (1, 'public', NULL), (2, 'public', now())`,
		`INSERT INTO target_collection_summary_projection VALUES (1), (2)`,
		`INSERT INTO target_collection_members VALUES
			(1, 'course', 1, 'trail', 'inherit_collection', NULL),
			(1, 'course', 2, 'trail', 'inherit_collection', NULL),
			(1, 'course', 3, 'trail', 'owner_only', NULL),
			(1, 'place', 1, '', 'inherit_collection', NULL),
			(1, 'place', 2, 'poi', 'inherit_collection', NULL),
			(1, 'external_ref', NULL, 'poi', 'public_safe', NULL),
			(1, 'course', 1, 'trail', 'inherit_collection', now())`,
		read("down"),
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var correct bool
	if err := tx.QueryRow(ctx, `
		SELECT array_agg((public_member_count, public_counts_by_kind, public_counts_by_role)::text ORDER BY collection_id) = ARRAY[
			(3, '{"course": 1, "external_ref": 1, "place": 1}'::jsonb, '{"member": 1, "poi": 1, "trail": 1}'::jsonb)::text,
			(0, '{}'::jsonb, '{}'::jsonb)::text
		]
		FROM target_collection_summary_projection`).Scan(&correct); err != nil {
		t.Fatal(err)
	}
	if !correct {
		t.Error("restored counts differ from the visible members")
	}
	if _, err := tx.Exec(ctx, read("up")); err != nil {
		t.Fatalf("up: %v", err)
	}
	var columns int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = 'target_collection_summary_projection'`, schema).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 1 {
		t.Errorf("columns after up = %d, want 1", columns)
	}
}
