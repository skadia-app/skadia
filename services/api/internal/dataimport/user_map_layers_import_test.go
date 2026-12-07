package dataimport

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func importedUserMapLayerLabelsPeaks(t *testing.T, columns []string, row map[string]any) bool {
	t.Helper()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	sourceUserID := uuid.New().String()
	row["user_id"] = sourceUserID

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: sourceUserID,
		columns:      map[string][]string{"user_map_layers": columns},
		extraFiles: map[string][]byte{
			"data/user_map_layers.json": mustMarshalJSON(t, []map[string]any{row}),
		},
	})

	eng := newEngine(pool)
	if _, err := eng.RunImport(context.Background(), ImportInput{
		Source:       openZipSource(t, zipPath),
		TargetUserID: userID,
	}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var v bool
	if err := pool.QueryRow(context.Background(), `
		SELECT labels_peaks FROM user_map_layers WHERE user_id = $1 AND name = $2
	`, userID, row["name"]).Scan(&v); err != nil {
		t.Fatalf("read imported user map layer: %v", err)
	}
	return v
}

func TestImportUserMapLayerPreservesLabelsPeaks(t *testing.T) {
	got := importedUserMapLayerLabelsPeaks(t,
		[]string{"id", "user_id", "role", "name", "source_kind", "url_template", "labels_peaks"},
		map[string]any{
			"id":           1,
			"role":         "base",
			"name":         "Synthetic Labelled Base",
			"source_kind":  "raster_tiles",
			"url_template": "https://tiles.example.com/{z}/{x}/{y}.png",
			"labels_peaks": true,
		})
	if !got {
		t.Fatalf("labels_peaks = false, want true")
	}
}

// An export written before the column existed imports with the default.
func TestImportUserMapLayerDefaultsMissingLabelsPeaks(t *testing.T) {
	got := importedUserMapLayerLabelsPeaks(t,
		[]string{"id", "user_id", "role", "name", "source_kind", "url_template"},
		map[string]any{
			"id":           1,
			"role":         "base",
			"name":         "Synthetic Older Base",
			"source_kind":  "raster_tiles",
			"url_template": "https://tiles.example.com/{z}/{x}/{y}.png",
		})
	if got {
		t.Fatalf("labels_peaks = true, want default false")
	}
}
