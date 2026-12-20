package handler

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/garmin"
)

func TestImportGarminScanReadsOnlyTheExport(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	activityID := insertMinimalActivity(t, h.DB, userID)
	if _, err := pool.Exec(t.Context(), "UPDATE activities SET garmin_activity_id=1234 WHERE id=$1", activityID); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	folder := filepath.Join(root, "DI_CONNECT", "DI-Connect-Fitness")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "sample.json")
	if err := os.WriteFile(outside, []byte(`[{"summarizedActivitiesExport":[{"activityId":1234}]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "external_summarizedActivities.json")); err != nil {
		t.Fatal(err)
	}
	src := garmin.NewDirSource(root)
	if got, err := scanExistingGarminActivities(t.Context(), h, userID, src); err != nil || got != 0 {
		t.Errorf("scan counted entries outside the export: %d, %v", got, err)
	}

	if err := os.Rename(outside, filepath.Join(folder, "local_summarizedActivities.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := scanExistingGarminActivities(t.Context(), h, userID, src); err != nil || got != 1 {
		t.Errorf("scan should count the local entry: %d, %v", got, err)
	}
}
