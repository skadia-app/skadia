package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func readLabelsPeaksMigrationSQL(t *testing.T, direction string) string {
	t.Helper()
	matches, err := filepath.Glob("*_map_layers_labels_peaks." + direction + ".sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected exactly one *_map_layers_labels_peaks.%s.sql file, got %v (err=%v)", direction, matches, err)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read %s: %v", matches[0], err)
	}
	return string(b)
}

func systemLabelsPeaks(t *testing.T, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) map[string]bool {
	t.Helper()
	rows, err := q.Query(context.Background(),
		`SELECT key, labels_peaks FROM map_layers WHERE is_system = true`)
	if err != nil {
		t.Fatalf("query map_layers.labels_peaks: %v", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		var v bool
		if err := rows.Scan(&key, &v); err != nil {
			t.Fatalf("scan map_layers: %v", err)
		}
		out[key] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate map_layers: %v", err)
	}
	return out
}

func columnExists(t *testing.T, tx pgx.Tx, table, column string) bool {
	t.Helper()
	var exists bool
	if err := tx.QueryRow(context.Background(), `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
		)`, table, column).Scan(&exists); err != nil {
		t.Fatalf("lookup %s.%s: %v", table, column, err)
	}
	return exists
}

// TestMigration_MapLayersLabelsPeaks_SeedAndGuard checks the seeded flag on
// the system base maps, the default on user layers, the URL guard, and the
// down/up round trip.
func TestMigration_MapLayersLabelsPeaks_SeedAndGuard(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	want := map[string]bool{
		"osm": true, "topo": true, "cyclosm": true,
		"satellite": false, "dark": false, "offline": false,
	}
	got := systemLabelsPeaks(t, pool)
	for key, w := range want {
		g, ok := got[key]
		if !ok {
			t.Fatalf("system map layer %q missing (got %v)", key, got)
		}
		if g != w {
			t.Errorf("map_layers[%q].labels_peaks = %v, want %v", key, g, w)
		}
	}

	upSQL := readLabelsPeaksMigrationSQL(t, "up")
	downSQL := readLabelsPeaksMigrationSQL(t, "down")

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

	// A user layer created without the column value gets false.
	var userID string
	if err := tx.QueryRow(ctx, `
		WITH n AS (SELECT 'labels-peaks-' || gen_random_uuid()::text AS name)
		INSERT INTO users (username, email, registration_source)
		SELECT name, name || '@example.com', 'test' FROM n
		RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert synthetic user: %v", err)
	}
	var userFlag bool
	if err := tx.QueryRow(ctx, `
		INSERT INTO user_map_layers (user_id, role, name, source_kind, url_template)
		VALUES ($1, 'base', 'Synthetic Base', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png')
		RETURNING labels_peaks`, userID).Scan(&userFlag); err != nil {
		t.Fatalf("insert user map layer: %v", err)
	}
	if userFlag {
		t.Errorf("user_map_layers.labels_peaks defaults to true, want false")
	}

	// Down drops both columns, twice without error.
	exec("down.sql", downSQL)
	exec("down.sql again", downSQL)
	for _, table := range []string{"map_layers", "user_map_layers"} {
		if columnExists(t, tx, table, "labels_peaks") {
			t.Fatalf("%s.labels_peaks still exists after down", table)
		}
	}

	// A customized topo URL is not flagged; the seeded osm and cyclosm are.
	exec("customize topo", `UPDATE map_layers SET url_template = 'https://tiles.example.com/custom/{z}/{x}/{y}.png'
		WHERE key = 'topo' AND is_system = true`)
	exec("up.sql", upSQL)
	exec("up.sql again", upSQL)
	got = systemLabelsPeaks(t, tx)
	if !got["osm"] || !got["cyclosm"] {
		t.Errorf("seeded osm/cyclosm not flagged after up: %v", got)
	}
	if got["topo"] {
		t.Errorf("customized topo flagged after up: %v", got)
	}
	if got["satellite"] || got["dark"] || got["offline"] {
		t.Errorf("base maps without peak labels flagged after up: %v", got)
	}
	if err := tx.QueryRow(ctx,
		`SELECT labels_peaks FROM user_map_layers WHERE user_id = $1`, userID,
	).Scan(&userFlag); err != nil {
		t.Fatalf("read user map layer after up: %v", err)
	}
	if userFlag {
		t.Errorf("existing user layer flagged after up, want false")
	}
}
