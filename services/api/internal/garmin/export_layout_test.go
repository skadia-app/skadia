package garmin

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

// An export repacked without its top folder holds the same parts.
func TestExportWithoutItsTopFolder(t *testing.T) {
	_, userID := garminGearTestDB(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	ctx := dbaccount.As(t.Context(), userID)
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	start := time.Date(2031, 3, 1, 8, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"sample_100_ride.tcx": syntheticTCX("Biking", start)})
	writeGarminFitnessFile(t, dir, "sample_summarizedActivities.json",
		fmt.Sprintf(`[{"summarizedActivitiesExport":[{"activityId":51,"startTimeGmt":%d}]}]`, start.UnixMilli()))
	writeGarminFitnessFile(t, dir, "sample_gear.json",
		`[{"gearDTOS":[{"gearPk":41,"uuid":"repacked-gear","gearTypeName":"Bike"}],"gearActivityDTOs":{"41":[{"activityId":51}]}}]`)
	src := NewDirSource(filepath.Join(dir, "DI_CONNECT"))

	for _, imp := range []DataImporter{&ActivitiesImporter{}, &GearImporter{}} {
		if found, count, err := imp.Detect(src); !found || count != 1 || err != nil {
			t.Fatalf("%s detection = %t, %d, %v", imp.Name(), found, count, err)
		}
	}
	params := ImportParams{DB: db, UserID: userID, Source: src, ImportService: svc}
	if result, err := (&GearImporter{}).Import(ctx, params); err != nil || result.Imported != 1 || len(result.Errors) != 0 {
		t.Fatalf("gear import = %+v, %v", result, err)
	}
	if result, err := (&ActivitiesImporter{}).Import(ctx, params); err != nil || result.Imported != 1 || len(result.Errors) != 0 {
		t.Fatalf("activity import = %+v, %v", result, err)
	}
	// The summary gives the activity its ID and links its gear.
	activity, err := db.GetActivityIDByGarminID(ctx, userID, 51)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ListActivityGearAssignments(ctx, userID, activity); err != nil || len(rows) != 1 {
		t.Fatalf("gear assignments = %+v, %v", rows, err)
	}
	if count, err := CountExistingActivityFiles(ctx, db, userID, src); err != nil || count != 1 {
		t.Fatalf("existing files = %d, %v, want 1", count, err)
	}
}

// Every part that cannot be read says so instead of looking absent or empty.
func TestDetectionReportsUnreadableParts(t *testing.T) {
	detectors := map[string]struct {
		imp  DataImporter
		file string
	}{
		"activities": {&ActivitiesImporter{}, "DI-Connect-Uploaded-Files/UploadedFiles_0-_Part1.zip"},
		"monitoring": {&MonitoringFITImporter{}, "DI-Connect-Uploaded-Files/UploadedFiles_0-_Part1.zip"},
		"gear":       {&GearImporter{}, "DI-Connect-Fitness/sample_gear.json"},
		"health":     {&StepsImporter{}, "DI-Connect-Aggregator/UDSFile_1.json"},
		"courses":    {&CoursesImporter{}, "DI-Connect-Routing/sample_courses_1.json"},
	}
	for name, tt := range detectors {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "DI_CONNECT", filepath.FromSlash(tt.file))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, _, err := tt.imp.Detect(NewDirSource(dir)); err == nil {
				t.Error("an unreadable file is not reported")
			}
			if _, _, err := tt.imp.Detect(NewDirSource(filepath.Join(dir, "gone"))); err == nil {
				t.Error("an unreadable export is not reported")
			}
		})
	}
}
