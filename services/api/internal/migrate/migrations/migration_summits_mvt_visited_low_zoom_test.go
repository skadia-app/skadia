package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func readSummitsMvtVisitedLowZoomSQL(t *testing.T, direction string) string {
	t.Helper()
	matches, err := filepath.Glob("*_summits_mvt_visited_low_zoom." + direction + ".sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected exactly one *_summits_mvt_visited_low_zoom.%s.sql file, got %v (err=%v)", direction, matches, err)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read %s: %v", matches[0], err)
	}
	return string(b)
}

// TestMigration_SummitsMvtVisitedLowZoom_TwoUsers checks the zoom ranges of
// the summit tiles for two users: nothing below zoom 7, only the requesting
// user's visited summits and passes from zoom 7 to 9, all named summits and
// passes from zoom 10.
func TestMigration_SummitsMvtVisitedLowZoom_TwoUsers(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	upSQL := readSummitsMvtVisitedLowZoomSQL(t, "up")
	downSQL := readSummitsMvtVisitedLowZoomSQL(t, "down")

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

	ownerID := uuid.NewString()
	otherID := uuid.NewString()
	ownerActivity := uuid.NewString()
	otherActivity := uuid.NewString()
	for _, id := range []string{ownerID, otherID} {
		exec("insert synthetic user",
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			id, "lowzoom-"+id[:8], "lowzoom-"+id[:8]+"@example.com")
	}
	exec("insert owner activity",
		`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', NOW())`,
		ownerActivity, ownerID)
	exec("insert other activity",
		`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', NOW())`,
		otherActivity, otherID)

	// Synthetic POIs close together, far outside real OSM id ranges. The way
	// summit shares its number with the visited node summit and must not
	// count as visited. The other user's visit lies a few kilometres away.
	const (
		ownerSummitID = int64(990000000201)
		ownerPassID   = int64(990000000202)
		unvisitedID   = int64(990000000203)
		otherSummitID = int64(990000000204)
		unnamedID     = int64(990000000205)
	)
	exec("insert synthetic osm_pois",
		`INSERT INTO osm_pois (id, osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		 (990000000201, $1, 'N', 'Low Zoom Owner Summit', 'summit', 'peak',    'peak', 2101, ST_SetSRID(ST_MakePoint(10.0105, 47.0105), 4326)),
		 (990000000202, $2, 'N', 'Low Zoom Owner Pass',   'pass',   'highway', 'road', 1901, ST_SetSRID(ST_MakePoint(10.0125, 47.0112), 4326)),
		 (990000000203, $3, 'N', 'Low Zoom Unvisited',    'summit', 'peak',    'peak', 2103, ST_SetSRID(ST_MakePoint(10.0110, 47.0110), 4326)),
		 (990000000206, $1, 'W', 'Low Zoom Way Summit',   'summit', 'natural', 'peak', 2106, ST_SetSRID(ST_MakeEnvelope(10.0130, 47.0125, 10.0140, 47.0135), 4326)),
		 (990000000204, $4, 'N', 'Low Zoom Other Summit', 'summit', 'peak',    'peak', 2104, ST_SetSRID(ST_MakePoint(10.0300, 47.0300), 4326)),
		 (990000000205, $5, 'N', NULL,                    'summit', 'peak',    'peak', 2105, ST_SetSRID(ST_MakePoint(10.0115, 47.0115), 4326))`,
		ownerSummitID, ownerPassID, unvisitedID, otherSummitID, unnamedID)
	exec("insert synthetic geo tags",
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id) VALUES
		 ($1, 'summit', 'Low Zoom Owner Summit', 'N', $3),
		 ($1, 'pass',   'Low Zoom Owner Pass',   'N', $4),
		 ($1, 'summit', 'Low Zoom Unnamed',      'N', $6),
		 ($2, 'summit', 'Low Zoom Other Summit', 'N', $5)`,
		ownerActivity, otherActivity, ownerSummitID, ownerPassID, otherSummitID, unnamedID)

	// Re-executing up.sql must be safe while the migration is applied.
	exec("re-exec up.sql", upSQL)
	assertSummitsMvtSecurity(t, tx, "after up")

	type poi struct {
		kind    string
		visited bool
	}
	tileFor := func(z int, userID string) map[string]poi {
		t.Helper()
		x, y := lonLatToTile(10.0120, 47.0120, z)
		params := `{}`
		if userID != "" {
			params = `{"user_id":"` + userID + `"}`
		}
		var mvt []byte
		if err := tx.QueryRow(ctx, `SELECT summits_mvt($1, $2, $3, $4::json)`, z, x, y, params).Scan(&mvt); err != nil {
			t.Fatalf("summits_mvt z%d: %v", z, err)
		}
		got := map[string]poi{}
		for _, props := range mvtFeatureProps(t, mvt, "summits") {
			name, _ := props["name"].(string)
			v, ok := props["visited"].(bool)
			if !ok {
				t.Fatalf("z%d: POI %q has no boolean visited property: %v", z, name, props)
			}
			kind, _ := props["kind"].(string)
			if _, dup := got[name]; dup {
				t.Fatalf("z%d: POI %q rendered more than once", z, name)
			}
			got[name] = poi{kind: kind, visited: v}
		}
		return got
	}
	names := func(m map[string]poi) []string {
		out := make([]string, 0, len(m))
		for n := range m {
			out = append(out, n)
		}
		sort.Strings(out)
		return out
	}
	assertExact := func(label string, got, want map[string]poi) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got POIs %v, want %v", label, names(got), want)
		}
		for n, w := range want {
			if g, ok := got[n]; !ok || g != w {
				t.Fatalf("%s: POI %q = %+v (present=%v), want %+v", label, n, g, ok, w)
			}
		}
	}
	// From zoom 10 the tile holds every named POI of the area; other tests
	// may have left real POIs in the test database, so only the synthetic
	// ones are compared.
	assertContains := func(label string, got, want map[string]poi) {
		t.Helper()
		for n, w := range want {
			if g, ok := got[n]; !ok || g != w {
				t.Fatalf("%s: POI %q = %+v (present=%v), want %+v; got %v", label, n, g, ok, w, names(got))
			}
		}
	}

	ownerLow := map[string]poi{
		"Low Zoom Owner Summit": {"summit", true},
		"Low Zoom Owner Pass":   {"pass", true},
	}
	otherLow := map[string]poi{
		"Low Zoom Other Summit": {"summit", true},
	}

	// Zoom 6: empty for everybody.
	for _, uid := range []string{ownerID, otherID, ""} {
		assertExact("z6 user "+uid, tileFor(6, uid), map[string]poi{})
	}

	// Zoom 7 and 9: only the requesting user's visited, named POIs.
	for _, z := range []int{7, 9} {
		assertExact("owner low zoom", tileFor(z, ownerID), ownerLow)
		assertExact("other low zoom", tileFor(z, otherID), otherLow)
		assertExact("no user low zoom", tileFor(z, ""), map[string]poi{})
	}
	if got := tileFor(7, "not-a-uuid"); len(got) != 0 {
		t.Fatalf("z7 malformed user: expected an empty tile, got %v", names(got))
	}

	// Zoom 10: all named POIs, visited flags per user.
	assertContains("owner z10", tileFor(10, ownerID), map[string]poi{
		"Low Zoom Owner Summit": {"summit", true},
		"Low Zoom Owner Pass":   {"pass", true},
		"Low Zoom Unvisited":    {"summit", false},
		"Low Zoom Way Summit":   {"summit", false},
		"Low Zoom Other Summit": {"summit", false},
	})
	assertContains("other z10", tileFor(10, otherID), map[string]poi{
		"Low Zoom Owner Summit": {"summit", false},
		"Low Zoom Owner Pass":   {"pass", false},
		"Low Zoom Unvisited":    {"summit", false},
		"Low Zoom Way Summit":   {"summit", false},
		"Low Zoom Other Summit": {"summit", true},
	})

	// down restores the previous definition: nothing below zoom 10, still
	// SECURITY DEFINER with the pinned search_path.
	exec("exec down.sql", downSQL)
	assertSummitsMvtSecurity(t, tx, "after down")
	if got := tileFor(9, ownerID); len(got) != 0 {
		t.Fatalf("z9 after down: expected an empty tile, got %v", names(got))
	}
	assertContains("owner z10 after down", tileFor(10, ownerID), map[string]poi{
		"Low Zoom Owner Summit": {"summit", true},
		"Low Zoom Unvisited":    {"summit", false},
	})
	var hasIndex bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('idx_osm_pois_osm_id') IS NOT NULL`).Scan(&hasIndex); err != nil {
		t.Fatalf("lookup idx_osm_pois_osm_id: %v", err)
	}
	if !hasIndex {
		t.Fatalf("down dropped idx_osm_pois_osm_id, which an earlier migration owns")
	}

	exec("exec up.sql roundtrip", upSQL)
	assertSummitsMvtSecurity(t, tx, "after roundtrip")
	assertExact("owner z9 after roundtrip", tileFor(9, ownerID), ownerLow)
}
