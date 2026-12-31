package migrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// While another session holds the table, as a running backup does, the
// migration fails and leaves the points and a clean version behind. The next
// attempt waits for a short table maintenance and empties the table without any
// repair. The lines of the map stay.
func TestMigration_EmptyHeatmapPoints_HeldTable(t *testing.T) {
	ctx := t.Context()
	pool, m := databaseBefore(t, "empty_heatmap_points")
	before, err := ReadSchemaVersion(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	user, activity := uuid.NewString(), uuid.NewString()
	execRuleSQL(t, pool, `INSERT INTO users (id, username, registration_source) VALUES ($1, 'sample-rider', 'test')`, user)
	execRuleSQL(t, pool, `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', now())`, activity, user)
	const line = `ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)', 4326)`
	execRuleSQL(t, pool, `INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857)
		VALUES ($1, $2, 'cycling', `+line+`, ST_Transform(`+line+`, 3857))`, user, activity)
	addPoints := func() {
		t.Helper()
		execRuleSQL(t, pool, `INSERT INTO heatmap_points (user_id, activity_id, sport_type, geom)
			SELECT $1, $2, 'cycling', (ST_DumpPoints(`+line+`)).geom`, user, activity)
	}
	addPoints()
	check := func(step string, wantLines, wantPoints int, wantVersion int64) {
		t.Helper()
		var lines, points int
		var version int64
		var clean bool
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM heatmap_lines), (SELECT count(*) FROM heatmap_points),
			max(version), count(*) = 1 AND NOT bool_or(dirty) FROM schema_migrations`).Scan(&lines, &points, &version, &clean); err != nil {
			t.Fatal(err)
		}
		if lines != wantLines || points != wantPoints || version != wantVersion || !clean {
			t.Fatalf("%s: %d lines, %d points, version %d, clean %t; want %d, %d, %d, true",
				step, lines, points, version, clean, wantLines, wantPoints, wantVersion)
		}
	}

	backup, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	execRuleSQL(t, backup, `LOCK TABLE heatmap_points IN ACCESS SHARE MODE`)
	up, err := migrationFS.ReadFile("migrations/" + m.name)
	if err != nil {
		t.Fatal(err)
	}
	const wait = "SET LOCAL lock_timeout = '3s';"
	if strings.Count(string(up), wait) != 1 {
		t.Fatalf("the migration must limit its lock wait with %q", wait)
	}
	// All attempts fail here, so a shorter wait only saves time.
	short := strings.Replace(string(up), wait, "SET LOCAL lock_timeout = '100ms';", 1)
	if err := applyMigration(ctx, pool, m, short); err == nil || !strings.Contains(err.Error(), "start again when that session has finished") {
		t.Fatalf("migration while the table is held: %v, want the advice to start again", err)
	}
	check("held table", 1, 2, before)
	if err := backup.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// An automatic vacuum gives way after about a second.
	vacuum, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, vacuum, `LOCK TABLE heatmap_points IN SHARE UPDATE EXCLUSIVE MODE`)
	freed := make(chan error, 1)
	time.AfterFunc(1100*time.Millisecond, func() { freed <- vacuum.Rollback(context.WithoutCancel(ctx)) })
	err = applyPendingMigration(ctx, pool, m)
	if err := <-freed; err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatalf("next attempt: %v", err)
	}
	check("next attempt", 1, 0, m.version)

	// An older version may have filled the table again before the way back.
	addPoints()
	down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, pool, string(down))
	check("way back", 1, 2, m.version)
}
