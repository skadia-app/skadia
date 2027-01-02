package migrations_test

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func findHeatmapLinesMvtActivityIDMigrationFiles(t *testing.T) (upPath, downPath string) {
	t.Helper()
	upMatches, err := filepath.Glob("*_heatmap_lines_mvt_activity_id.up.sql")
	if err != nil {
		t.Fatalf("glob up.sql: %v", err)
	}
	if len(upMatches) != 1 {
		t.Fatalf("expected 1 *_heatmap_lines_mvt_activity_id.up.sql file, got %v", upMatches)
	}
	downMatches, err := filepath.Glob("*_heatmap_lines_mvt_activity_id.down.sql")
	if err != nil {
		t.Fatalf("glob down.sql: %v", err)
	}
	if len(downMatches) != 1 {
		t.Fatalf("expected 1 *_heatmap_lines_mvt_activity_id.down.sql file, got %v", downMatches)
	}
	return upMatches[0], downMatches[0]
}

func lonLatToTile(lon, lat float64, z int) (int, int) {
	n := math.Pow(2, float64(z))
	x := int(math.Floor((lon + 180.0) / 360.0 * n))
	latRad := lat * math.Pi / 180.0
	y := int(math.Floor((1.0 - math.Log(math.Tan(latRad)+1.0/math.Cos(latRad))/math.Pi) / 2.0 * n))
	return x, y
}

func TestMigration_HeatmapLinesMvtActivityID_SQLStructure(t *testing.T) {
	upPath, downPath := findHeatmapLinesMvtActivityIDMigrationFiles(t)

	upBytes, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatalf("read %s: %v", upPath, err)
	}
	downBytes, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatalf("read %s: %v", downPath, err)
	}
	upSQL := string(upBytes)
	downSQL := string(downBytes)

	for _, needle := range []string{
		"pg_get_functiondef('heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure)",
		"hl.activity_id::text AS activity_id",
		"could not patch heatmap_lines_mvt SELECT list",
	} {
		if !strings.Contains(upSQL, needle) {
			t.Fatalf("%s missing %q", upPath, needle)
		}
	}

	for _, needle := range []string{
		"pg_get_functiondef('heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure)",
		"hl.activity_id::text AS activity_id",
		"could not revert heatmap_lines_mvt SELECT list",
	} {
		if !strings.Contains(downSQL, needle) {
			t.Fatalf("%s missing %q", downPath, needle)
		}
	}
}

func TestMigration_HeatmapLinesMvtActivityID_LiveMVT(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	upPath, downPath := findHeatmapLinesMvtActivityIDMigrationFiles(t)
	upBytes, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatalf("read %s: %v", upPath, err)
	}
	downBytes, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatalf("read %s: %v", downPath, err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// A later migration moved the body into another function. Undo it first.
	_, sharedDown := migrationSQLFilesByTopic(t, "map_for_others")
	if _, err := tx.Exec(ctx, sharedDown); err != nil {
		t.Fatalf("undo map_for_others: %v", err)
	}

	var def string
	if err := tx.QueryRow(ctx, `SELECT pg_get_functiondef('heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure)`).Scan(&def); err != nil {
		t.Fatalf("read heatmap_lines_mvt definition: %v", err)
	}
	if !strings.Contains(def, "hl.activity_id::text AS activity_id") {
		t.Fatalf("heatmap_lines_mvt missing activity_id projection after up migration:\n%s", def)
	}

	userID := uuid.NewString()
	activityID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "mvt-"+userID[:8], "mvt-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert synthetic user: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps)
		 VALUES ($1, $2, 'cycling', NOW(), true)`,
		activityID, userID,
	); err != nil {
		t.Fatalf("insert synthetic activity: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
		 VALUES
		 (
		     $1, $2, 'cycling',
		     ST_GeomFromText('LINESTRING(10.000 50.000, 10.002 50.002, 10.004 50.004)', 4326),
		     ST_Transform(ST_GeomFromText('LINESTRING(10.000 50.000, 10.002 50.002, 10.004 50.004)', 4326), 3857),
		     CURRENT_DATE
		 ),
		 (
		     $1, NULL, 'cycling',
		     ST_GeomFromText('LINESTRING(10.001 50.001, 10.003 50.003, 10.005 50.005)', 4326),
		     ST_Transform(ST_GeomFromText('LINESTRING(10.001 50.001, 10.003 50.003, 10.005 50.005)', 4326), 3857),
		     CURRENT_DATE
		 )`,
		userID, activityID,
	); err != nil {
		t.Fatalf("insert synthetic heatmap_lines: %v", err)
	}

	// Verify up.sql idempotency guard when re-executed while already applied.
	if _, err := tx.Exec(ctx, string(upBytes)); err != nil {
		t.Fatalf("re-exec up.sql idempotency: %v", err)
	}

	z := 12
	tileX, tileY := lonLatToTile(10.002, 50.002, z)

	var mvt []byte
	if err := tx.QueryRow(ctx,
		`SELECT heatmap_lines_mvt($1, $2, $3, json_build_object('user_id', $4::text))`,
		z, tileX, tileY, userID,
	).Scan(&mvt); err != nil {
		t.Fatalf("call heatmap_lines_mvt: %v", err)
	}
	if len(mvt) == 0 {
		t.Fatal("expected non-empty MVT payload")
	}
	if !bytes.Contains(mvt, []byte("activity_id")) {
		t.Fatalf("expected MVT payload to contain property key 'activity_id'")
	}
	if !bytes.Contains(mvt, []byte(activityID)) {
		t.Fatalf("expected MVT payload to contain synthetic activityID %s", activityID)
	}

	// Verify down -> up roundtrip and idempotency inside the rolled-back transaction.
	if _, err := tx.Exec(ctx, string(downBytes)); err != nil {
		t.Fatalf("exec down.sql: %v", err)
	}
	if _, err := tx.Exec(ctx, string(downBytes)); err != nil {
		t.Fatalf("re-exec down.sql idempotency: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT pg_get_functiondef('heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure)`).Scan(&def); err != nil {
		t.Fatalf("read functiondef after down: %v", err)
	}
	if strings.Contains(def, "hl.activity_id::text AS activity_id") {
		t.Fatalf("heatmap_lines_mvt still contains activity_id after down migration")
	}
	var mvtDown []byte
	if err := tx.QueryRow(ctx,
		`SELECT heatmap_lines_mvt($1, $2, $3, json_build_object('user_id', $4::text))`,
		z, tileX, tileY, userID,
	).Scan(&mvtDown); err != nil {
		t.Fatalf("call heatmap_lines_mvt after down: %v", err)
	}
	if len(mvtDown) == 0 {
		t.Fatal("expected non-empty MVT payload after down migration")
	}
	if bytes.Contains(mvtDown, []byte("activity_id")) {
		t.Fatalf("expected MVT payload after down migration not to contain key 'activity_id'")
	}
	if bytes.Contains(mvtDown, []byte(activityID)) {
		t.Fatalf("expected MVT payload after down migration not to contain activityID %s", activityID)
	}

	if _, err := tx.Exec(ctx, string(upBytes)); err != nil {
		t.Fatalf("exec up.sql roundtrip: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT pg_get_functiondef('heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure)`).Scan(&def); err != nil {
		t.Fatalf("read functiondef after up roundtrip: %v", err)
	}
	if !strings.Contains(def, "hl.activity_id::text AS activity_id") {
		t.Fatalf("heatmap_lines_mvt missing activity_id after up roundtrip")
	}
	var mvtUpAgain []byte
	if err := tx.QueryRow(ctx,
		`SELECT heatmap_lines_mvt($1, $2, $3, json_build_object('user_id', $4::text))`,
		z, tileX, tileY, userID,
	).Scan(&mvtUpAgain); err != nil {
		t.Fatalf("call heatmap_lines_mvt after up roundtrip: %v", err)
	}
	if len(mvtUpAgain) == 0 {
		t.Fatal("expected non-empty MVT payload after up roundtrip")
	}
	if !bytes.Contains(mvtUpAgain, []byte("activity_id")) {
		t.Fatalf("expected MVT payload after up roundtrip to contain key 'activity_id'")
	}
	if !bytes.Contains(mvtUpAgain, []byte(activityID)) {
		t.Fatalf("expected MVT payload after up roundtrip to contain synthetic activityID %s", activityID)
	}
}
