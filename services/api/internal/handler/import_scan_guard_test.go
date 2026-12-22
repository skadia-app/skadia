package handler

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/garmin"
)

func TestImportGarminScanUsesConfinedZIP(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	activityID := insertMinimalActivity(t, h.DB, userID)
	if _, err := pool.Exec(t.Context(), "UPDATE activities SET garmin_activity_id=1234 WHERE id=$1", activityID); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	folder := filepath.Join(root, "DI_CONNECT", "DI-Connect-Uploaded-Files")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "sample.zip")
	f, err := os.Create(outside)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	if _, err := w.Create("sample_1234_track.fit"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "UploadedFiles_external.zip")); err != nil {
		t.Fatal(err)
	}
	src := garmin.NewDirSource(root)
	if got, err := scanExistingGarminActivities(t.Context(), h, userID, src); err != nil || got != 0 {
		t.Errorf("scan counted entries outside the export: %d, %v", got, err)
	}

	if err := os.Rename(outside, filepath.Join(folder, "UploadedFiles_local.zip")); err != nil {
		t.Fatal(err)
	}
	if got, err := scanExistingGarminActivities(t.Context(), h, userID, src); err != nil || got != 1 {
		t.Errorf("scan should count the local entry: %d, %v", got, err)
	}
}
