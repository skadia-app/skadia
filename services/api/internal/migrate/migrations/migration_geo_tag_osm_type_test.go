package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func readGeoTagOsmTypeMigration(t *testing.T) (up, down string) {
	t.Helper()
	read := func(suffix string) string {
		matches, err := filepath.Glob("*_geo_tag_osm_type." + suffix + ".sql")
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 *_geo_tag_osm_type.%s.sql file, got %v (err %v)", suffix, matches, err)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("up"), read("down")
}

func TestMigration_GeoTagOsmType_SQLStructure(t *testing.T) {
	up, down := readGeoTagOsmTypeMigration(t)
	for _, needle := range []string{
		"ALTER TABLE osm_pois ADD COLUMN IF NOT EXISTS osm_type",
		"ALTER TABLE activity_geo_tags ADD COLUMN IF NOT EXISTS osm_type",
		"ON activity_geo_tags (activity_id, osm_type, osm_id) NULLS NOT DISTINCT",
		"LEFT JOIN visited v ON v.osm_type = p.osm_type AND v.osm_id = p.osm_id",
	} {
		if !strings.Contains(up, needle) {
			t.Errorf("up.sql missing %q", needle)
		}
	}
	for _, needle := range []string{
		"LEFT JOIN visited v ON v.osm_id = p.osm_id",
		"ON activity_geo_tags (activity_id, osm_id)",
		"ALTER TABLE activity_geo_tags DROP COLUMN IF EXISTS osm_type",
		"ALTER TABLE osm_pois DROP COLUMN IF EXISTS osm_type",
	} {
		if !strings.Contains(down, needle) {
			t.Errorf("down.sql missing %q", needle)
		}
	}
}

// TestMigration_GeoTagOsmType_BackfillAndVisited rolls the migration back
// inside a transaction, seeds the pre-migration shape (no osm_type), applies
// it again and checks the backfill, the unique index and the summit tiles.
func TestMigration_GeoTagOsmType_BackfillAndVisited(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	up, down := readGeoTagOsmTypeMigration(t)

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
		userID, "osmtype-"+userID[:8], "osmtype-"+userID[:8]+"@example.com")
	exec("insert activity",
		`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', NOW())`,
		activityID, userID)

	// Synthetic POIs (ids far outside real OSM ranges). sharedID is used by
	// a summit node and an unrelated summit way; ambiguousID by a summit node
	// and a summit way where the tag position decides.
	const (
		sharedID    = int64(990000000201)
		ambiguousID = int64(990000000202)
		relationID  = int64(-990000000203)
		orphanID    = int64(990000000204)
		orphanRelID = int64(-990000000205)
		boundaryID  = int64(990000000206)
		riverID     = int64(990000000207)
		forestID    = int64(990000000208)
	)
	exec("insert osm_pois",
		`INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom) VALUES
		 ($1, 'Synthetic Node Summit', 'summit', 'natural', 'peak', ST_SetSRID(ST_MakePoint(10.0105, 47.0105), 4326)),
		 ($1, 'Synthetic Way Summit',  'summit', 'natural', 'peak', ST_SetSRID(ST_MakeEnvelope(10.0130, 47.0125, 10.0140, 47.0135), 4326)),
		 ($2, 'Synthetic Ambiguous',   'summit', 'natural', 'peak', ST_SetSRID(ST_MakePoint(10.5000, 47.5000), 4326)),
		 ($2, 'Synthetic Ambiguous',   'summit', 'natural', 'peak', ST_SetSRID(ST_MakeEnvelope(10.6000, 47.6000, 10.6010, 47.6010), 4326)),
		 ($3, 'Synthetic Relation',    'summit', 'natural', 'peak', ST_SetSRID(ST_Multi(ST_MakeEnvelope(10.7000, 47.7000, 10.7010, 47.7010)), 4326))`,
		sharedID, ambiguousID, relationID)

	// Tags: the node summit is visited; the ambiguous tag sits at the way's
	// centroid; orphans have no POI any more.
	exec("insert geo tags",
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_id, lat, lng, source) VALUES
		 ($1, 'summit',        'Synthetic Node Summit', $2, 47.0105, 10.0105, NULL),
		 ($1, 'summit',        'Synthetic Ambiguous',   $3, 47.6005, 10.6005, NULL),
		 ($1, 'summit',        'Synthetic Relation',    $4, NULL, NULL, NULL),
		 ($1, 'summit',        'Synthetic Orphan',      $5, NULL, NULL, NULL),
		 ($1, 'pass',          'Synthetic Orphan Rel',  $6, NULL, NULL, NULL),
		 ($1, 'settlement',    'Synthetic Town',        $7, NULL, NULL, 'boundary'),
		 ($1, 'flowing_water', 'Synthetic River',       $8, NULL, NULL, NULL),
		 ($1, 'forest',        'Synthetic Forest',      $9, NULL, NULL, NULL)`,
		activityID, sharedID, ambiguousID, relationID, orphanID, orphanRelID, boundaryID, riverID, forestID)

	exec("up.sql", up)
	// Re-executing up.sql must be safe while the migration is applied.
	exec("up.sql re-exec", up)
	assertSummitsMvtSecurity(t, tx, "after up")

	// osm_pois rejects unknown object types.
	if _, err := tx.Exec(ctx, `SAVEPOINT poi_type`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO osm_pois (osm_id, osm_type, name, category, type, geom)
		 VALUES (1, 'X', 'Synthetic Bad POI', 'summit', 'natural', ST_SetSRID(ST_MakePoint(10, 47), 4326))`,
	); err == nil {
		t.Fatalf("osm_pois accepted an invalid osm_type")
	}
	exec("rollback to savepoint", `ROLLBACK TO SAVEPOINT poi_type`)

	poiType := func(name string) []string {
		t.Helper()
		rows, err := tx.Query(ctx, `SELECT osm_type FROM osm_pois WHERE name = $1 ORDER BY osm_type`, name)
		if err != nil {
			t.Fatalf("query osm_pois %q: %v", name, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect osm_pois %q: %v", name, err)
		}
		return got
	}
	for name, want := range map[string]string{
		"Synthetic Node Summit": "N",
		"Synthetic Way Summit":  "W",
		"Synthetic Ambiguous":   "N,W",
		"Synthetic Relation":    "R",
	} {
		if got := strings.Join(poiType(name), ","); got != want {
			t.Errorf("osm_pois %q osm_type = %q, want %q", name, got, want)
		}
	}

	for name, want := range map[string]*string{
		"Synthetic Node Summit": new("N"),
		"Synthetic Ambiguous":   new("W"), // closest POI to the stored tag position
		"Synthetic Relation":    new("R"),
		"Synthetic Orphan":      nil, // node or way cannot be decided
		"Synthetic Orphan Rel":  new("R"),
		"Synthetic Town":        new("R"),
		"Synthetic River":       new("W"),
		"Synthetic Forest":      nil,
	} {
		var got *string
		if err := tx.QueryRow(ctx,
			`SELECT osm_type FROM activity_geo_tags WHERE activity_id = $1 AND name = $2`,
			activityID, name,
		).Scan(&got); err != nil {
			t.Fatalf("query tag %q: %v", name, err)
		}
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Errorf("tag %q osm_type = %v, want %v", name, deref(got), deref(want))
		}
	}

	// A way tag with the same number as the node tag is a different object
	// and is allowed on the same activity; a second node tag is not.
	exec("insert way tag with shared id",
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id)
		 VALUES ($1, 'summit', 'Synthetic Way Summit', 'W', $2)`, activityID, sharedID)
	if _, err := tx.Exec(ctx, `SAVEPOINT dup`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id)
		 VALUES ($1, 'summit', 'Synthetic Node Summit', 'N', $2)`, activityID, sharedID,
	); err == nil {
		t.Fatalf("duplicate node tag was accepted")
	}
	exec("rollback to savepoint", `ROLLBACK TO SAVEPOINT dup`)
	if _, err := tx.Exec(ctx, `SAVEPOINT bad_type`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id)
		 VALUES ($1, 'summit', 'Synthetic Bad Type', 'X', 1)`, activityID,
	); err == nil {
		t.Fatalf("invalid osm_type was accepted")
	}
	exec("rollback to savepoint", `ROLLBACK TO SAVEPOINT bad_type`)
	exec("delete way tag", `DELETE FROM activity_geo_tags WHERE activity_id = $1 AND osm_type = 'W' AND osm_id = $2`,
		activityID, sharedID)

	// Summit tiles: only the node summit is visited, not the way summit with
	// the same number.
	z := 14
	tileX, tileY := lonLatToTile(10.0120, 47.0120, z)
	var mvt []byte
	if err := tx.QueryRow(ctx, `SELECT summits_mvt($1, $2, $3, $4::json)`,
		z, tileX, tileY, `{"user_id":"`+userID+`"}`).Scan(&mvt); err != nil {
		t.Fatalf("summits_mvt: %v", err)
	}
	visited := map[string]bool{}
	for _, props := range mvtFeatureProps(t, mvt, "summits") {
		name, _ := props["name"].(string)
		v, _ := props["visited"].(bool)
		visited[name] = v
	}
	if !visited["Synthetic Node Summit"] {
		t.Errorf("node summit not visited: %v", visited)
	}
	if v, ok := visited["Synthetic Way Summit"]; !ok || v {
		t.Errorf("way summit with the same number: present=%v visited=%v, want present and not visited", ok, v)
	}

	// Down keeps one tag per (activity_id, osm_id) and restores the old index.
	exec("insert way tag again",
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id)
		 VALUES ($1, 'summit', 'Synthetic Way Summit', 'W', $2)`, activityID, sharedID)
	exec("down.sql roundtrip", down)
	assertSummitsMvtSecurity(t, tx, "after down")
	var shared int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1 AND osm_id = $2`,
		activityID, sharedID,
	).Scan(&shared); err != nil {
		t.Fatalf("count shared tags: %v", err)
	}
	if shared != 1 {
		t.Errorf("after down: %d tags with the shared id, want 1", shared)
	}
	var oldIndex *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('activity_geo_tags_activity_osm_id_key')::text`).Scan(&oldIndex); err != nil {
		t.Fatalf("lookup old index: %v", err)
	}
	if oldIndex == nil {
		t.Errorf("down did not restore activity_geo_tags_activity_osm_id_key")
	}
	exec("up.sql roundtrip", up)
}

// assertSummitsMvtSecurity checks that summits_mvt keeps running with its
// owner's privileges and a pinned search_path; CREATE OR REPLACE resets both
// unless they are restated.
func assertSummitsMvtSecurity(t *testing.T, tx pgx.Tx, label string) {
	t.Helper()
	var definer bool
	var config []string
	if err := tx.QueryRow(context.Background(), `
		SELECT prosecdef, COALESCE(proconfig, '{}')
		FROM pg_proc WHERE oid = 'summits_mvt(integer,integer,integer,json)'::regprocedure`,
	).Scan(&definer, &config); err != nil {
		t.Fatalf("%s: lookup summits_mvt: %v", label, err)
	}
	if !definer {
		t.Errorf("%s: summits_mvt is not SECURITY DEFINER", label)
	}
	if len(config) != 1 || config[0] != "search_path=pg_catalog, public, pg_temp" {
		t.Errorf("%s: summits_mvt config = %v, want pinned search_path", label, config)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
