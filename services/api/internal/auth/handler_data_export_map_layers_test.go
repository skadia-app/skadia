package auth

import (
	"context"
	"testing"
)

func TestDataExportIncludesUserMapLayerLabelsPeaks(t *testing.T) {
	pool := openGearExportDB(t)
	ctx := context.Background()
	userA := createUserForGearTest(t, pool)
	userB := createUserForGearTest(t, pool)

	if _, err := pool.Exec(ctx, `
		INSERT INTO user_map_layers (user_id, role, name, source_kind, url_template, labels_peaks, sort_order)
		VALUES ($1, 'base', 'Synthetic Labelled', 'raster_tiles', 'https://tiles.example.com/a/{z}/{x}/{y}.png', true, 1),
		       ($1, 'base', 'Synthetic Plain', 'raster_tiles', 'https://tiles.example.com/b/{z}/{x}/{y}.png', false, 2),
		       ($2, 'base', 'Synthetic Other', 'raster_tiles', 'https://tiles.example.com/c/{z}/{x}/{y}.png', true, 1)
	`, userA, userB); err != nil {
		t.Fatalf("insert user map layers: %v", err)
	}

	zipPath := runExportForUser(t, pool, userA)
	rows := readZIPEntry(t, zipPath, "data/user_map_layers.json")
	if len(rows) != 2 {
		t.Fatalf("user_map_layers rows = %d, want 2: %#v", len(rows), rows)
	}
	want := map[string]bool{"Synthetic Labelled": true, "Synthetic Plain": false}
	for _, row := range rows {
		name, _ := row["name"].(string)
		w, known := want[name]
		if !known {
			t.Fatalf("unexpected exported layer %q", name)
		}
		if got, ok := row["labels_peaks"].(bool); !ok || got != w {
			t.Fatalf("layer %q labels_peaks = %v, want %v", name, row["labels_peaks"], w)
		}
	}
}
