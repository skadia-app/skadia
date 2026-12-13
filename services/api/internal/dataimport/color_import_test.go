package dataimport

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNormalizeImportColors(t *testing.T) {
	row := map[string]any{"color": "#abc", "text_color": "red;background:url(x)"}
	warnings := normalizeImportColors("tags", row)
	if row["color"] != "#aabbcc" || row["text_color"] != "#FFFFFF" {
		t.Errorf("tags row = %v, want color #aabbcc and text_color #FFFFFF", row)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "text_color") || strings.Contains(warnings[0], "url") {
		t.Errorf("warnings = %v, want one naming only text_color", warnings)
	}

	row = map[string]any{"color": ""}
	if w := normalizeImportColors("custom_maps", row); len(w) != 0 || row["color"] != "#F97316" {
		t.Errorf("empty map color: row = %v, warnings = %v; want the default without warning", row, w)
	}

	row = map[string]any{"color": "  "}
	if w := normalizeImportColors("custom_maps", row); len(w) != 0 || row["color"] != "#F97316" {
		t.Errorf("blank map color: row = %v, warnings = %v; want the default without warning", row, w)
	}

	row = map[string]any{"color": nil, "text_color": nil}
	if w := normalizeImportColors("tags", row); len(w) != 0 || row["color"] != "#6366F1" || row["text_color"] != "#FFFFFF" {
		t.Errorf("null tag colors: row = %v, warnings = %v; want the defaults without warning", row, w)
	}

	row = map[string]any{"color": nil}
	if w := normalizeImportColors("user_privacy_zones", row); len(w) != 0 || row["color"] != "#F97316" {
		t.Errorf("null zone color: row = %v, warnings = %v; want the default without warning", row, w)
	}

	row = map[string]any{"color": nil}
	if w := normalizeImportColors("custom_map_markers", row); len(w) != 0 || row["color"] != nil {
		t.Errorf("null marker color: row = %v, warnings = %v; want NULL without warning", row, w)
	}

	row = map[string]any{"name": "x"}
	if w := normalizeImportColors("tags", row); len(w) != 0 || len(row) != 1 {
		t.Errorf("missing tag colors: row = %v, warnings = %v; want the row unchanged", row, w)
	}

	row = map[string]any{"color": 42}
	if w := normalizeImportColors("user_privacy_zones", row); len(w) != 1 || row["color"] != "#F97316" {
		t.Errorf("numeric zone color: row = %v, warnings = %v; want the default with a warning", row, w)
	}

	row = map[string]any{"color": "blue"}
	if w := normalizeImportColors("custom_map_markers", row); len(w) != 1 || row["color"] != nil {
		t.Errorf("marker color: row = %v, warnings = %v; want NULL with a warning", row, w)
	}

	row = map[string]any{"color": "blue"}
	if w := normalizeImportColors("activities", row); len(w) != 0 || row["color"] != "blue" {
		t.Errorf("unrelated table changed: row = %v, warnings = %v", row, w)
	}
}

// Imported colors pass the color check of the API: a row with a color that
// is not a hex color is imported with the default color and a warning.
func TestImportReplacesInvalidColors(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	mapOldID := uuid.New().String()
	const bad = "red;background-image:url(https://example.invalid/x)"

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		tags: []map[string]any{
			{"id": uuid.New().String(), "user_id": sourceUserID, "name": "Synthetic Bad Tag", "color": bad, "text_color": "#fff"},
			{"id": uuid.New().String(), "user_id": sourceUserID, "name": "Synthetic Good Tag", "color": "#123456", "text_color": "#000000"},
			{"id": uuid.New().String(), "user_id": sourceUserID, "name": "Synthetic Null Tag", "color": nil, "text_color": nil},
		},
		columns: map[string][]string{
			"tags":               {"id", "user_id", "name", "color", "text_color"},
			"custom_maps":        {"id", "user_id", "name", "color"},
			"custom_map_markers": {"id", "map_id", "user_id", "name", "lat", "lng", "color"},
			"user_privacy_zones": {"id", "user_id", "name", "center", "radius_m", "color"},
		},
		extraFiles: map[string][]byte{
			"data/custom_maps.json": mustMarshalJSON(t, []map[string]any{
				{"id": mapOldID, "user_id": sourceUserID, "name": "Synthetic Map", "color": bad},
			}),
			"data/custom_map_markers.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.New().String(), "map_id": mapOldID, "user_id": sourceUserID, "name": "Synthetic Marker", "lat": 46.5, "lng": 9.5, "color": bad},
			}),
			"data/user_privacy_zones.json": mustMarshalJSON(t, []map[string]any{
				{
					"id": uuid.New().String(), "user_id": sourceUserID, "name": "Synthetic Zone",
					"center":   map[string]any{"type": "Point", "coordinates": []any{9.5, 46.5}},
					"radius_m": 150, "color": bad,
				},
			}),
		},
	})

	res, err := newEngine(pool).RunImport(context.Background(), ImportInput{
		Source:       openZipSource(t, zipPath),
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	read := func(sql string) string {
		t.Helper()
		var v *string
		if err := pool.QueryRow(context.Background(), sql, userID).Scan(&v); err != nil {
			t.Fatalf("query %q: %v", sql, err)
		}
		if v == nil {
			return "<null>"
		}
		return *v
	}
	checks := []struct{ sql, want string }{
		{`SELECT color || ' ' || text_color FROM tags WHERE user_id = $1 AND name = 'Synthetic Bad Tag'`, "#6366F1 #ffffff"},
		{`SELECT color || ' ' || text_color FROM tags WHERE user_id = $1 AND name = 'Synthetic Good Tag'`, "#123456 #000000"},
		{`SELECT color || ' ' || text_color FROM tags WHERE user_id = $1 AND name = 'Synthetic Null Tag'`, "#6366F1 #FFFFFF"},
		{`SELECT color FROM custom_maps WHERE user_id = $1 AND name = 'Synthetic Map'`, "#F97316"},
		{`SELECT color FROM custom_map_markers WHERE user_id = $1 AND name = 'Synthetic Marker'`, "<null>"},
		{`SELECT color FROM user_privacy_zones WHERE user_id = $1 AND name = 'Synthetic Zone'`, "#F97316"},
	}
	for _, c := range checks {
		if got := read(c.sql); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}

	var colorWarnings int
	for _, w := range res.Warnings {
		if strings.Contains(w, "not a hex color") {
			colorWarnings++
		}
		if strings.Contains(w, "example.invalid") {
			t.Errorf("warning repeats the imported value: %q", w)
		}
	}
	if colorWarnings != 4 {
		t.Errorf("color warnings = %d, want 4; warnings = %v", colorWarnings, res.Warnings)
	}
}
