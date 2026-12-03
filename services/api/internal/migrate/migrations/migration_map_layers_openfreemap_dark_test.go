package migrations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

var switchPattern = regexp.MustCompile(`\{switch:([a-z0-9]+(?:,[a-z0-9]+)*)\}`)

func expandSwitchURLs(template string) []string {
	m := switchPattern.FindStringSubmatch(template)
	if len(m) != 2 {
		return []string{template}
	}
	parts := strings.Split(m[1], ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.Replace(template, m[0], p, 1))
	}
	return out
}

func cspMatchesOrigin(csp, directive, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())

	for _, raw := range strings.Split(csp, ";") {
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) == 0 || fields[0] != directive {
			continue
		}
		for _, expr := range fields[1:] {
			parts := strings.SplitN(expr, "://", 2)
			if len(parts) != 2 {
				continue
			}
			exprScheme := strings.ToLower(parts[0])
			exprHost := strings.ToLower(strings.SplitN(parts[1], "/", 2)[0])
			if exprScheme != scheme {
				continue
			}
			if strings.HasPrefix(exprHost, "*.") {
				suffix := exprHost[1:]
				if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
					return true
				}
				continue
			}
			if host == exprHost {
				return true
			}
		}
	}
	return false
}

func readDarkMigrationSQL(t *testing.T, direction string) string {
	t.Helper()
	matches, err := filepath.Glob("*_map_layers_openfreemap_dark." + direction + ".sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected exactly one *_map_layers_openfreemap_dark.%s.sql file, got %v (err=%v)", direction, matches, err)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read %s: %v", matches[0], err)
	}
	return string(b)
}

func TestMigration_MapLayersOpenFreeMapDark_AndCSPParity(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	// 1. Verify migrated system 'dark' layer points to OpenFreeMap Dark vector style.
	var sourceKind string
	var urlTemplate, styleURL, attribution *string
	var minZoom, maxZoom *int16
	err := pool.QueryRow(ctx, `
		SELECT source_kind, url_template, style_url, attribution, min_zoom, max_zoom
		FROM map_layers
		WHERE key = 'dark' AND is_system = true
	`).Scan(&sourceKind, &urlTemplate, &styleURL, &attribution, &minZoom, &maxZoom)
	if err != nil {
		t.Fatalf("query dark system layer: %v", err)
	}
	if sourceKind != "vector_style" {
		t.Errorf("dark.source_kind = %q, want vector_style", sourceKind)
	}
	if urlTemplate != nil {
		t.Errorf("dark.url_template = %q, want NULL", *urlTemplate)
	}
	if styleURL == nil || *styleURL != "https://tiles.openfreemap.org/styles/dark" {
		t.Errorf("dark.style_url = %v, want https://tiles.openfreemap.org/styles/dark", styleURL)
	}
	if attribution == nil || !strings.Contains(*attribution, "OpenFreeMap") || !strings.Contains(*attribution, "OpenMapTiles") {
		t.Errorf("dark.attribution = %v, want OpenFreeMap + OpenMapTiles attribution", attribution)
	}
	if maxZoom == nil || *maxZoom != 19 {
		t.Errorf("dark.max_zoom = %v, want 19", maxZoom)
	}
	if minZoom != nil && maxZoom != nil && *minZoom > *maxZoom {
		t.Errorf("dark.min_zoom (%d) > dark.max_zoom (%d)", *minZoom, *maxZoom)
	}

	// 2. Verify EVERY seeded external system map_layers URL (not empty or relative same-origin)
	// matches CSP img-src and connect-src.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)
	middleware.SecurityHeaders(false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	csp := rec.Header().Get("Content-Security-Policy")

	rows, err := pool.Query(ctx, `
		SELECT key, COALESCE(url_template, style_url, '')
		FROM map_layers
		WHERE is_system = true
	`)
	if err != nil {
		t.Fatalf("query system map_layers: %v", err)
	}
	defer rows.Close()

	checkedExternal := 0
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			t.Fatalf("scan map_layers: %v", err)
		}
		if raw == "" || strings.HasPrefix(raw, "/") {
			continue
		}
		for _, expanded := range expandSwitchURLs(raw) {
			checkedExternal++
			if !cspMatchesOrigin(csp, "img-src", expanded) {
				t.Errorf("system map layer %q URL %q is blocked by CSP img-src", key, expanded)
			}
			if !cspMatchesOrigin(csp, "connect-src", expanded) {
				t.Errorf("system map layer %q URL %q is blocked by CSP connect-src", key, expanded)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate map_layers: %v", err)
	}
	if checkedExternal < 5 {
		t.Errorf("expected at least 5 external system map layer URLs checked against CSP, got %d", checkedExternal)
	}

	// 3. Verify .down.sql + .up.sql round-trip, min_zoom clamping, and customization guards inside a rolled-back tx.
	upSQL := readDarkMigrationSQL(t, "up")
	downSQL := readDarkMigrationSQL(t, "down")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Down restores Carto Dark.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down.sql: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT source_kind, url_template, style_url
		FROM map_layers WHERE key = 'dark' AND is_system = true
	`).Scan(&sourceKind, &urlTemplate, &styleURL); err != nil {
		t.Fatalf("query after down: %v", err)
	}
	if sourceKind != "raster_tiles" || urlTemplate == nil || !strings.Contains(*urlTemplate, "basemaps.cartocdn.com") || styleURL != nil {
		t.Fatalf("unexpected row after down.sql: kind=%q url=%v style=%v", sourceKind, urlTemplate, styleURL)
	}

	// If min_zoom was raised to 20 while max_zoom was 20, up.sql must clamp min_zoom to 19.
	if _, err := tx.Exec(ctx, `
		UPDATE map_layers SET min_zoom = 20 WHERE key = 'dark' AND is_system = true
	`); err != nil {
		t.Fatalf("set min_zoom=20: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("exec up.sql: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT source_kind, style_url, min_zoom, max_zoom
		FROM map_layers WHERE key = 'dark' AND is_system = true
	`).Scan(&sourceKind, &styleURL, &minZoom, &maxZoom); err != nil {
		t.Fatalf("query after up: %v", err)
	}
	if sourceKind != "vector_style" || styleURL == nil || *styleURL != "https://tiles.openfreemap.org/styles/dark" {
		t.Fatalf("unexpected row after up.sql: kind=%q style=%v", sourceKind, styleURL)
	}
	if minZoom == nil || *minZoom != 19 || maxZoom == nil || *maxZoom != 19 {
		t.Errorf("expected min_zoom clamped to 19 and max_zoom=19, got min=%v max=%v", minZoom, maxZoom)
	}

	// Non-default Carto URL (e.g. direct-SQL with paid API key) must NOT be overwritten by up.sql.
	customCartoURL := "https://{switch:a,b,c}.basemaps.cartocdn.com/dark_all/{z}/{x}/{y}.png?api_key=custom"
	if _, err := tx.Exec(ctx, `
		UPDATE map_layers
		SET source_kind = 'raster_tiles', url_template = $1, style_url = NULL
		WHERE key = 'dark' AND is_system = true
	`, customCartoURL); err != nil {
		t.Fatalf("seed custom carto dark: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("exec up.sql on custom carto row: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT source_kind, url_template
		FROM map_layers WHERE key = 'dark' AND is_system = true
	`).Scan(&sourceKind, &urlTemplate); err != nil {
		t.Fatalf("query custom carto row: %v", err)
	}
	if sourceKind != "raster_tiles" || urlTemplate == nil || *urlTemplate != customCartoURL {
		t.Errorf("up.sql overwrote customized dark layer: kind=%q url=%v", sourceKind, urlTemplate)
	}

	// Non-default vector_style URL must NOT be overwritten by down.sql.
	customStyleURL := "https://example.org/styles/custom-dark.json"
	if _, err := tx.Exec(ctx, `
		UPDATE map_layers
		SET source_kind = 'vector_style', url_template = NULL, style_url = $1
		WHERE key = 'dark' AND is_system = true
	`, customStyleURL); err != nil {
		t.Fatalf("seed custom vector dark: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down.sql on custom vector row: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT source_kind, style_url
		FROM map_layers WHERE key = 'dark' AND is_system = true
	`).Scan(&sourceKind, &styleURL); err != nil {
		t.Fatalf("query custom vector row: %v", err)
	}
	if sourceKind != "vector_style" || styleURL == nil || *styleURL != customStyleURL {
		t.Errorf("down.sql overwrote customized dark vector layer: kind=%q style=%v", sourceKind, styleURL)
	}
}
