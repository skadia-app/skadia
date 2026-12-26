package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const (
	offlineBasemapExpectedAttribution = `<a href="https://protomaps.com">Protomaps</a> &copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>`
	offlineBasemapLegacyAttribution   = `Lokale PMTiles via @protomaps/basemaps`
)

func readOfflineBasemapMigrationSQL(t *testing.T, direction string) string {
	t.Helper()
	matches, err := filepath.Glob("*_map_layers_offline_basemap." + direction + ".sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected exactly one *_map_layers_offline_basemap.%s.sql file, got %v (err=%v)", direction, matches, err)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read %s: %v", matches[0], err)
	}
	return string(b)
}

func TestMigration_MapLayersOfflineBasemap_UpDownAndGuards(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	// 1. After migrations have run, seeded 'local' is gone and 'offline' has the new attribution.
	var localCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM map_layers WHERE key = 'local'`).Scan(&localCount); err != nil {
		t.Fatalf("count local layer: %v", err)
	}
	if localCount != 0 {
		t.Errorf("local layer count = %d, want 0", localCount)
	}

	var attribution string
	if err := pool.QueryRow(ctx, `SELECT attribution FROM map_layers WHERE key = 'offline' AND is_system = true`).Scan(&attribution); err != nil {
		t.Fatalf("query offline attribution: %v", err)
	}
	if attribution != offlineBasemapExpectedAttribution {
		t.Errorf("offline attribution = %q, want %q", attribution, offlineBasemapExpectedAttribution)
	}

	upSQL := readOfflineBasemapMigrationSQL(t, "up")
	downSQL := readOfflineBasemapMigrationSQL(t, "down")

	// 2. Verify down + up round-trip and customization guards inside a rolled-back tx.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down.sql: %v", err)
	}

	var name, styleURL string
	var sortOrder int
	if err := tx.QueryRow(ctx, `
		SELECT name, style_url, sort_order
		FROM map_layers
		WHERE key = 'local' AND is_system = true
	`).Scan(&name, &styleURL, &sortOrder); err != nil {
		t.Fatalf("query restored local layer: %v", err)
	}
	if name != "Lokal" || styleURL != "/api/v1/tiles/style.json" || sortOrder != 6 {
		t.Errorf("restored local = (%q, %q, %d), want (Lokal, /api/v1/tiles/style.json, 6)", name, styleURL, sortOrder)
	}

	if err := tx.QueryRow(ctx, `SELECT attribution FROM map_layers WHERE key = 'offline' AND is_system = true`).Scan(&attribution); err != nil {
		t.Fatalf("query reverted offline attribution: %v", err)
	}
	if attribution != offlineBasemapLegacyAttribution {
		t.Errorf("reverted offline attribution = %q, want %q", attribution, offlineBasemapLegacyAttribution)
	}

	// Re-apply up.sql and confirm both changes take effect again.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-exec up.sql: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM map_layers WHERE key = 'local'`).Scan(&localCount); err != nil {
		t.Fatalf("re-count local: %v", err)
	}
	if localCount != 0 {
		t.Errorf("local count after re-up = %d, want 0", localCount)
	}
	if err := tx.QueryRow(ctx, `SELECT attribution FROM map_layers WHERE key = 'offline' AND is_system = true`).Scan(&attribution); err != nil {
		t.Fatalf("query offline after re-up: %v", err)
	}
	if attribution != offlineBasemapExpectedAttribution {
		t.Errorf("offline attribution after re-up = %q, want %q", attribution, offlineBasemapExpectedAttribution)
	}

	// Guard: a customized 'local' layer with a different style_url must survive up.sql.
	if _, err := tx.Exec(ctx, `
		INSERT INTO map_layers (
			key, role, name, source_kind, style_url, attribution,
			min_zoom, max_zoom, enabled, sort_order, is_system
		) VALUES (
			'local', 'base', 'Custom Local', 'vector_style', 'https://tiles.example.test/style.json', 'Custom',
			0, 16, true, 6, true
		)
	`); err != nil {
		t.Fatalf("seed custom local layer: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("exec up.sql with custom local: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM map_layers WHERE key = 'local'`).Scan(&localCount); err != nil {
		t.Fatalf("count custom local: %v", err)
	}
	if localCount != 1 {
		t.Errorf("up.sql deleted customized local layer (count=%d)", localCount)
	}

	// Guard: a customized 'offline' attribution must survive both down.sql and up.sql.
	const customAttr = "Custom Offline Attribution"
	if _, err := tx.Exec(ctx, `
		UPDATE map_layers SET attribution = $1 WHERE key = 'offline' AND is_system = true
	`, customAttr); err != nil {
		t.Fatalf("set custom offline attribution: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down.sql with custom offline attribution: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT attribution FROM map_layers WHERE key = 'offline' AND is_system = true`).Scan(&attribution); err != nil {
		t.Fatalf("query custom offline attribution after down: %v", err)
	}
	if attribution != customAttr {
		t.Errorf("down.sql overwrote customized offline attribution: got %q, want %q", attribution, customAttr)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("exec up.sql with custom offline attribution: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT attribution FROM map_layers WHERE key = 'offline' AND is_system = true`).Scan(&attribution); err != nil {
		t.Fatalf("query custom offline attribution after up: %v", err)
	}
	if attribution != customAttr {
		t.Errorf("up.sql overwrote customized offline attribution: got %q, want %q", attribution, customAttr)
	}
}
