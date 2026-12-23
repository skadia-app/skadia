package auth

import (
	"archive/zip"
	"context"
	"io"
	"strings"
	"testing"
)

func TestDataExportIncludesUserMapLayerTileSizeAreaAndCategory(t *testing.T) {
	pool := openGearExportDB(t)
	userID := createUserForGearTest(t, pool)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO user_map_layers (user_id, name, url_template, tile_size, bounds_west, bounds_south, bounds_east, bounds_north, category)
		VALUES ($1, 'Synthetic Area', 'https://tiles.example.com/{z}/{x}/{y}.png', 512, 10.5, 47, 12, 48.25, 'weather')
	`, userID); err != nil {
		t.Fatal(err)
	}
	rows := readZIPEntry(t, runExportForUser(t, pool, userID), "data/user_map_layers.json")
	if len(rows) != 1 {
		t.Fatalf("got %d rows: %v", len(rows), rows)
	}
	for field, want := range map[string]any{
		"tile_size": 512.0, "bounds_west": 10.5, "bounds_south": 47.0, "bounds_east": 12.0, "bounds_north": 48.25,
		"category": "weather",
	} {
		if rows[0][field] != want {
			t.Errorf("%s = %v, want %v", field, rows[0][field], want)
		}
	}
}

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

func TestDataExportOmitsMapLayerKey(t *testing.T) {
	const stored = "synthetic-encrypted-key"
	pool := openGearExportDB(t)
	userID := createUserForGearTest(t, pool)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO user_map_layers (user_id, name, url_template, proxy_through_backend, auth_header, auth_secret_enc, auth_secret_origins)
		VALUES ($1, 'Synthetic Key', 'https://tiles.example.com/{z}/{x}/{y}.png', true, 'X-Api-Key', $2, '{https://tiles.example.com:443}')
	`, userID, stored); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(runExportForUser(t, pool, userID))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	exported := false
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		exported = exported || strings.Contains(string(content), "X-Api-Key")
		if strings.Contains(string(content), stored) {
			t.Errorf("%s contains the key", file.Name)
		}
	}
	if !exported {
		t.Error("the layer is not in the export")
	}
}
