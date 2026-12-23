package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// Both directions run only against a minimal, synthetic schema in a transaction.
func TestMigration_SegmentZoneHidden_RoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	migrate := func(direction string) {
		t.Helper()
		files, err := filepath.Glob("*_segment_zone_hidden." + direction + ".sql")
		if err != nil || len(files) != 1 {
			t.Fatalf("migration files: %v, %v", files, err)
		}
		data, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		exec(string(data))
	}
	userID := uuid.NewString()
	area := func() (area float64) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT ST_Area(skadia_privacy_zones_geom($1)::geography)`, userID).Scan(&area); err != nil {
			t.Fatal(err)
		}
		return area
	}
	schema := "zone_hidden_" + uuid.NewString()[:8]
	exec(`CREATE SCHEMA ` + schema)
	exec(`SET LOCAL search_path = ` + schema + `, public`)
	exec(`CREATE TABLE segments (id uuid PRIMARY KEY, visibility text NOT NULL)`)
	exec(`CREATE TABLE user_privacy_zones (user_id uuid, zone_type text, polygon geometry, center geometry, radius_m integer, is_active boolean)`)
	exec(`INSERT INTO user_privacy_zones VALUES
		($1, 'circle', NULL, ST_SetSRID(ST_MakePoint(8, 47), 4326), 100, true),
		($1, 'circle', NULL, ST_SetSRID(ST_MakePoint(8.1, 47), 4326), 100, false),
		($1, 'polygon', ST_MakeEnvelope(8.2, 47, 8.201, 47.001, 4326), ST_SetSRID(ST_MakePoint(8.2, 47), 4326), 200, true)`, userID)

	migrate("up")
	after := area()
	exec(`INSERT INTO segments VALUES (gen_random_uuid(), 'private', now()), (gen_random_uuid(), 'public', NULL)`)
	migrate("down")
	// A circle of 100 m has 31 416 m², the polygon about 76 m by 111 m.
	if before := area(); before != after || before < 38_000 || before > 41_000 {
		t.Fatalf("zone area = %f before and %f after the migration", before, after)
	}
	migrate("up")
	if _, err := tx.Exec(ctx, `INSERT INTO segments VALUES (gen_random_uuid(), 'public', now())`); err == nil {
		t.Fatal("a public segment may carry the mark")
	}
}
