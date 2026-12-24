package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func zoneMigrationSQL(t *testing.T, name string) string {
	t.Helper()
	files, err := filepath.Glob("*_" + name + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// segmentZoneTouchTx runs the migration in both directions and up again, and
// then the later ones, against a minimal, synthetic schema.
func segmentZoneTouchTx(t *testing.T, later ...string) pgx.Tx {
	t.Helper()
	tx, err := migrationTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	schema := "zone_touch_" + uuid.NewString()[:8]
	steps := []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
		`CREATE TABLE segment_versions (id uuid PRIMARY KEY, segment_id uuid, track geometry(LineString, 4326),
			validity_basis text NOT NULL DEFAULT 'editor_asserted', valid_until_at timestamptz)`,
		`CREATE TABLE course_version_controls (segment_version_id uuid, geometry_shape text, geom geometry,
			hit_radius_m float8, area_radius_m float8)`,
		`CREATE TABLE segment_zone_confirmations (segment_id uuid PRIMARY KEY)`,
		`INSERT INTO segment_zone_confirmations VALUES (gen_random_uuid())`,
		`CREATE TABLE segment_efforts (activity_id uuid, user_id uuid, segment_version_id uuid, started_at timestamptz, elapsed_time_s int)`,
		zoneMigrationSQL(t, "segment_zone_touch.up"), zoneMigrationSQL(t, "segment_zone_touch.down"), zoneMigrationSQL(t, "segment_zone_touch.up"),
	}
	for _, name := range later {
		steps = append(steps, zoneMigrationSQL(t, name))
	}
	for _, sql := range steps {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	return tx
}

func TestMigration_SegmentZoneTouch_RoundTrip(t *testing.T) {
	tx := segmentZoneTouchTx(t)
	var confirmations int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM segment_zone_confirmations`).Scan(&confirmations); err != nil {
		t.Fatal(err)
	}
	if confirmations != 0 {
		t.Fatalf("confirmations = %d, want 0", confirmations)
	}
}

func TestMigration_SegmentZoneTouch_PublishedShape(t *testing.T) {
	checkPublishedShape(t, segmentZoneTouchTx(t))
}

func checkPublishedShape(t *testing.T, tx pgx.Tx) {
	t.Helper()
	// 0.01° of longitude are about 757 m here, 0.00001° about 0.8 m.
	const area = `ST_MakeEnvelope(8.00, 47.00, 8.01, 47.01, 4326)`
	const outside = `LINESTRING(8.02 47.005, 8.03 47.005)`
	const inside = `LINESTRING(7.99 47.005, 8.02 47.005)`
	for _, tc := range []struct {
		name    string
		line    string
		version string // validity_basis, valid_until_at
		control string // geometry_shape, geom, hit_radius_m, area_radius_m
		want    bool
	}{
		{name: "line crosses", line: inside, want: true},
		{name: "line outside", line: outside},
		{name: "line along the border", line: `LINESTRING(8.00 47.01, 8.01 47.01)`, want: true},
		{name: "line ends at the border", line: `LINESTRING(8.01 47.005, 8.02 47.005)`},
		{name: "less than a metre inside", line: `LINESTRING(8.00999 47.005, 8.02 47.005)`},
		{name: "two metres inside", line: `LINESTRING(8.00997 47.005, 8.02 47.005)`, want: true},
		{name: "retired version", line: inside, version: `'rollback_retired', NULL`},
		{name: "expired version", line: inside, version: `'editor_asserted', clock_timestamp() - interval '1 second'`},
		{name: "expires later", line: inside, version: `'editor_asserted', clock_timestamp() + interval '1 day'`, want: true},
		{name: "point reaches in", line: outside, control: `'point', ST_SetSRID(ST_MakePoint(8.0102, 47.005), 4326), 30, NULL`, want: true},
		{name: "point does not reach", line: outside, control: `'point', ST_SetSRID(ST_MakePoint(8.0102, 47.005), 4326), 10, NULL`},
		// The corner lies between two vertices of a coarse circle.
		{name: "wide point reaches in", line: outside, control: `'point', ST_Project(ST_SetSRID(ST_MakePoint(8.01, 47.01), 4326)::geography, 4990, radians(84.375))::geometry, 5000, NULL`, want: true},
		{name: "wide point does not reach", line: outside, control: `'point', ST_Project(ST_SetSRID(ST_MakePoint(8.01, 47.01), 4326)::geography, 5010, radians(84.375))::geometry, 5000, NULL`},
		{name: "circle reaches in", line: outside, control: `'circle', ST_SetSRID(ST_MakePoint(8.0102, 47.005), 4326), NULL, 30`, want: true},
		{name: "circle does not reach", line: outside, control: `'circle', ST_SetSRID(ST_MakePoint(8.0102, 47.005), 4326), NULL, 10`},
		{name: "polygon overlaps", line: outside, control: `'polygon', ST_MakeEnvelope(8.009, 47.00, 8.03, 47.01, 4326), NULL, NULL`, want: true},
		{name: "polygon shares the border", line: outside, control: `'polygon', ST_MakeEnvelope(8.01, 47.00, 8.03, 47.01, 4326), NULL, NULL`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segmentID, versionID := uuid.NewString(), uuid.NewString()
			version := tc.version
			if version == "" {
				version = `'editor_asserted', NULL`
			}
			if _, err := tx.Exec(t.Context(), `INSERT INTO segment_versions
				VALUES ($1, $2, ST_GeomFromText($3, 4326), `+version+`)`, versionID, segmentID, tc.line); err != nil {
				t.Fatal(err)
			}
			if tc.control != "" {
				if _, err := tx.Exec(t.Context(), `INSERT INTO course_version_controls VALUES ($1, `+tc.control+`)`, versionID); err != nil {
					t.Fatal(err)
				}
			}
			var got bool
			if err := tx.QueryRow(t.Context(), `SELECT skadia_segment_touches($1, `+area+`)`, segmentID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("touches = %t, want %t", got, tc.want)
			}
			// No zone at all.
			var none bool
			if err := tx.QueryRow(t.Context(), `SELECT skadia_segment_touches($1, NULL)`, segmentID).Scan(&none); err != nil {
				t.Fatal(err)
			}
			if none {
				t.Fatal("touches a missing area")
			}
		})
	}
}
