package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func findHeatmapMvtRequireUserMigrationFiles(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	read := func(pattern string) string {
		t.Helper()
		matches, err := filepath.Glob(pattern)
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 %s file, got %v (err=%v)", pattern, matches, err)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("*_heatmap_mvt_require_user.up.sql"), read("*_heatmap_mvt_require_user.down.sql")
}

// TestMigration_HeatmapMvtRequireUser_EmptyWithoutUser checks, as the tile
// server role, that the heatmap sources return the requested user's data and
// an empty tile when user_id is missing, blank or malformed; and that the down
// migration restores the previous "no filter" behavior.
func TestMigration_HeatmapMvtRequireUser_EmptyWithoutUser(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	upSQL, downSQL := findHeatmapMvtRequireUserMigrationFiles(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := uuid.NewString()
	activityID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "heatreq-"+userID[:8], "heatreq-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert synthetic user: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps) VALUES ($1, $2, 'cycling', NOW(), true)`,
		activityID, userID,
	); err != nil {
		t.Fatalf("insert synthetic activity: %v", err)
	}
	const line = `ST_GeomFromText('LINESTRING(11.000 48.000, 11.002 48.002, 11.004 48.004)', 4326)`
	if _, err := tx.Exec(ctx,
		`INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
		 VALUES ($1, $2, 'cycling', `+line+`, ST_Transform(`+line+`, 3857), CURRENT_DATE)`,
		userID, activityID,
	); err != nil {
		t.Fatalf("insert synthetic heatmap_lines: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO heatmap_points (user_id, activity_id, sport_type, geom, activity_date)
		 VALUES ($1, $2, 'cycling', ST_SetSRID(ST_MakePoint(11.002, 48.002), 4326), CURRENT_DATE)`,
		userID, activityID,
	); err != nil {
		t.Fatalf("insert synthetic heatmap_points: %v", err)
	}

	const z = 12
	x, y := lonLatToTile(11.002, 48.002, z)
	features := func(tx pgx.Tx, fn, layer, params string) int {
		t.Helper()
		var mvt []byte
		if err := tx.QueryRow(ctx, `SELECT `+fn+`($1, $2, $3, $4::json)`, z, x, y, params).Scan(&mvt); err != nil {
			t.Fatalf("%s(%s): %v", fn, params, err)
		}
		return len(mvtFeatureProps(t, mvt, layer))
	}
	sources := []struct{ fn, layer string }{
		{"heatmap_lines_mvt", "heatmap_lines"},
		{"heatmap_points_mvt", "heatmap_points"},
	}
	withoutUser := []string{`{}`, `{"user_id":""}`, `{"user_id":"  "}`, `{"user_id":"not-a-uuid"}`, `{"sport_type":"cycling"}`}

	// Head of the chain, called as the tile server role.
	if _, err := tx.Exec(ctx, "SAVEPOINT as_tiles"); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	asTileServerRole(ctx, t, tx, scopedTileRole(t, ctx, pool))
	for _, src := range sources {
		if n := features(tx, src.fn, src.layer, `{"user_id":"`+userID+`"}`); n == 0 {
			t.Errorf("%s: owner gets no features", src.fn)
		}
		for _, params := range withoutUser {
			if n := features(tx, src.fn, src.layer, params); n != 0 {
				t.Errorf("%s(%s): %d features, want an empty tile", src.fn, params, n)
			}
		}
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT as_tiles"); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}

	// Down restores the unfiltered result for a missing user_id.
	_, mapDown := migrationSQLFilesByTopic(t, "heatmap_outings")
	if _, err := tx.Exec(ctx, mapDown); err != nil {
		t.Fatalf("down of the later tile function: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down: %v", err)
	}
	for _, src := range sources {
		if n := features(tx, src.fn, src.layer, `{}`); n == 0 {
			t.Errorf("after down %s({}) is empty, want the previous unfiltered tile", src.fn)
		}
	}

	// Up applies again and stays idempotent; definer settings survive.
	for i := range 2 {
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("up run %d: %v", i+1, err)
		}
	}
	for _, src := range sources {
		if n := features(tx, src.fn, src.layer, `{}`); n != 0 {
			t.Errorf("after up %s({}) has %d features, want an empty tile", src.fn, n)
		}
		oid := tileFunctionOID(ctx, t, tx, "public", src.fn)
		s := readTileFunctionState(ctx, t, tx, oid)
		if !s.secDef || s.publicExec {
			t.Errorf("after up %s = %+v, want SECURITY DEFINER without PUBLIC EXECUTE", src.fn, s)
		}
	}
}
