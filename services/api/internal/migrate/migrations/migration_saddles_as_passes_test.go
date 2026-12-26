package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func readSaddlesAsPassesMigration(t *testing.T) (up, down string) {
	t.Helper()
	read := func(suffix string) string {
		matches, err := filepath.Glob("*_saddles_as_passes." + suffix + ".sql")
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 *_saddles_as_passes.%s.sql file, got %v (err %v)", suffix, matches, err)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("up"), read("down")
}

// TestMigration_SaddlesAsPasses_Reclassifies rolls the migration back inside a
// transaction, seeds saddles in the old summit category, applies it again and
// checks POIs, geo tags, stops, the summit tiles and the down migration.
func TestMigration_SaddlesAsPasses_Reclassifies(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	up, down := readSaddlesAsPassesMigration(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(label, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}
	exec("down.sql", down)

	userID, activityID := uuid.NewString(), uuid.NewString()
	exec("insert user",
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "saddle-"+userID[:8], "saddle-"+userID[:8]+"@example.com")
	exec("insert activity",
		`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', NOW())`,
		activityID, userID)

	const (
		peakID   = int64(990000000501)
		saddleID = int64(990000000502)
		orphanID = int64(990000000503)
	)
	exec("insert osm_pois",
		`INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		 ($1, 'N', 'Synthetic Peak',   'summit', 'natural', 'peak',   2100, ST_SetSRID(ST_MakePoint(10.0105, 47.0105), 4326)),
		 ($2, 'N', 'Synthetic Saddle', 'summit', 'natural', 'saddle', 1900, ST_SetSRID(ST_MakePoint(10.0110, 47.0110), 4326)),
		 ($2, 'W', 'Synthetic Way Peak', 'summit', 'natural', 'peak', 2000, ST_SetSRID(ST_MakeEnvelope(10.0130, 47.0125, 10.0140, 47.0135), 4326))`,
		peakID, saddleID)
	exec("insert geo tags",
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id) VALUES
		 ($1, 'summit', 'Synthetic Peak',     'N', $2),
		 ($1, 'summit', 'Synthetic Saddle',   'N', $3),
		 ($1, 'summit', 'Synthetic Way Peak', 'W', $3),
		 ($1, 'summit', 'Synthetic Orphan',   NULL, $4)`,
		activityID, peakID, saddleID, orphanID)
	exec("insert stops",
		`INSERT INTO activity_stops (activity_id, started_at, ended_at, duration_s, poi_type, poi_name, poi_category)
		 VALUES ($1, NOW(), NOW() + interval '10 minutes', 600, 'saddle', 'Synthetic Saddle', 'summit'),
		        ($1, NOW(), NOW() + interval '10 minutes', 600, 'peak',   'Synthetic Peak',   'summit')`,
		activityID)

	exec("up.sql", up)
	exec("up.sql re-exec", up)

	type row struct{ category, typ string }
	poi := func(name string) row {
		t.Helper()
		var r row
		if err := tx.QueryRow(ctx, `SELECT category, type FROM osm_pois WHERE name = $1`, name).Scan(&r.category, &r.typ); err != nil {
			t.Fatalf("query poi %q: %v", name, err)
		}
		return r
	}
	tagCategory := func(name string) string {
		t.Helper()
		var c string
		if err := tx.QueryRow(ctx,
			`SELECT category FROM activity_geo_tags WHERE activity_id = $1 AND name = $2`, activityID, name,
		).Scan(&c); err != nil {
			t.Fatalf("query tag %q: %v", name, err)
		}
		return c
	}
	stopCategory := func(poiType string) string {
		t.Helper()
		var c string
		if err := tx.QueryRow(ctx,
			`SELECT poi_category FROM activity_stops WHERE activity_id = $1 AND poi_type = $2`, activityID, poiType,
		).Scan(&c); err != nil {
			t.Fatalf("query stop %q: %v", poiType, err)
		}
		return c
	}

	if got := poi("Synthetic Saddle"); got != (row{"pass", "natural"}) {
		t.Errorf("saddle POI = %+v, want pass/natural", got)
	}
	if got := poi("Synthetic Peak"); got.category != "summit" {
		t.Errorf("peak POI category = %q, want summit", got.category)
	}
	for name, want := range map[string]string{
		"Synthetic Peak":     "summit",
		"Synthetic Saddle":   "pass",
		"Synthetic Way Peak": "summit", // same id as the saddle node, different object
		"Synthetic Orphan":   "summit", // no OSM type, cannot be matched
	} {
		if got := tagCategory(name); got != want {
			t.Errorf("tag %q category = %q, want %q", name, got, want)
		}
	}
	if got := stopCategory("saddle"); got != "pass" {
		t.Errorf("saddle stop category = %q, want pass", got)
	}
	if got := stopCategory("peak"); got != "summit" {
		t.Errorf("peak stop category = %q, want summit", got)
	}

	// Summit tiles draw the saddle as a visited pass.
	z := 14
	tileX, tileY := lonLatToTile(10.0120, 47.0120, z)
	var mvt []byte
	if err := tx.QueryRow(ctx, `SELECT summits_mvt($1, $2, $3, $4::json)`,
		z, tileX, tileY, `{"user_id":"`+userID+`"}`).Scan(&mvt); err != nil {
		t.Fatalf("summits_mvt: %v", err)
	}
	found := false
	for _, props := range mvtFeatureProps(t, mvt, "summits") {
		if props["name"] == "Synthetic Saddle" {
			found = true
			if props["kind"] != "pass" || props["subtype"] != "saddle" || props["visited"] != true {
				t.Errorf("saddle tile feature = %v, want kind pass, subtype saddle, visited", props)
			}
		}
	}
	if !found {
		t.Errorf("saddle missing from summit tile")
	}

	exec("down.sql roundtrip", down)
	if got := poi("Synthetic Saddle"); got.category != "summit" {
		t.Errorf("after down: saddle POI category = %q, want summit", got.category)
	}
	if got := tagCategory("Synthetic Saddle"); got != "summit" {
		t.Errorf("after down: saddle tag category = %q, want summit", got)
	}
	if got := stopCategory("saddle"); got != "summit" {
		t.Errorf("after down: saddle stop category = %q, want summit", got)
	}
	exec("up.sql roundtrip", up)
}
