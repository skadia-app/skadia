package handler

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/garmin"
)

func TestImportGarminScanReadsOnlyTheExport(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	activityID := insertMinimalActivity(t, h.DB, userID)
	raw := encodeReprocessFIT(t, typedef.SportCycling)
	if _, err := pool.Exec(t.Context(), "UPDATE activities SET file_hash=$2 WHERE id=$1", activityID, fmt.Sprintf("%x", sha256.Sum256(raw))); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	folder := filepath.Join(root, "DI_CONNECT", "DI-Connect-Uploaded-Files")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "sample.zip")
	file, err := os.Create(outside)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	entry, err := writer.Create("recording.fit")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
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
