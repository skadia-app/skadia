package importutil

import (
	"errors"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

// Every error of a run is counted under a reason that the account can be told.
func TestRunReportExplainsFailures(t *testing.T) {
	result := &ImportResult{Imported: 1}
	result.Fail(FailedFileUnreadable, "a.gpx", "read a.gpx: gone")
	result.Fail(FailedFileUnreadable, "b.gpx", "read b.gpx: gone")
	var report RunReport
	report.AddModule("activities", result, errors.New("stopped"))
	report.AddModule("profile", nil, errors.New("stopped"))
	want := []KindResult{
		{Kind: "activities", Created: 1, Failed: 3, Failures: []ReviewNote{
			{Reason: FailedFileUnreadable, Count: 2, Names: []string{"a.gpx", "b.gpx"}},
			{Reason: FailedModule, Count: 1, Names: []string{}}}},
		{Kind: "profile", Failed: 1, Failures: []ReviewNote{{Reason: FailedModule, Count: 1, Names: []string{}}}},
	}
	if !reflect.DeepEqual(report.Kinds, want) || len(report.Errors) != 4 {
		t.Fatalf("report: %+v", report)
	}
}

// Exports put the account's e-mail address in front of file names. Results show
// the rest of the name only.
func TestNotesLeaveOutMailAddresses(t *testing.T) {
	var result ImportResult
	for _, name := range []string{"athlete@example.com_9920001_ride1.tcx", "DI-Connect-Uploaded-Files/first.last+run@example.com_7.fit", "athlete@example.com", "Bike @home", "Tour@2020"} {
		result.Fail(FailedFileUnreadable, name, "activity 1 (tcx): invalid format")
		AddReview(&result.Review, ReviewRouteSport, name)
	}
	want := []string{"9920001_ride1.tcx", "DI-Connect-Uploaded-Files/7.fit", "Bike @home", "Tour@2020"}
	if got := result.Failures[0]; got.Count != 5 || !reflect.DeepEqual(got.Names, want) || !reflect.DeepEqual(result.Review[0].Names, want) {
		t.Fatalf("names %q, review %q", got.Names, result.Review[0].Names)
	}
}

func TestActivityResultCounts(t *testing.T) {
	for _, tc := range []struct {
		activity                  importer.ActivityResult
		created, updated, skipped int
	}{
		{importer.ActivityResult{Status: "created"}, 1, 0, 0},
		{importer.ActivityResult{Status: "enriched", ResumeStorage: true, Completed: true}, 1, 0, 0},
		{importer.ActivityResult{Status: "enriched", Completed: true}, 0, 0, 1},
		{importer.ActivityResult{Status: "enriched"}, 0, 0, 1},
		{importer.ActivityResult{Status: "replaced"}, 0, 0, 1},
		{importer.ActivityResult{Status: "skipped"}, 0, 0, 1},
		{importer.ActivityResult{Status: "enriched", RecordingReplaced: true}, 0, 1, 0},
		{importer.ActivityResult{Status: "replaced", RecordingReplaced: true}, 0, 1, 0},
	} {
		var result ImportResult
		result.ReportActivity(t.Context(), &database.ImportTracker{}, &tc.activity, nil)
		var report RunReport
		report.AddModule("activities", &result, nil)
		if k := report.Kinds[0]; k.Created != tc.created || k.Updated != tc.updated || k.Skipped != tc.skipped {
			t.Errorf("%+v led to %+v, want %d new, %d updated, %d skipped", tc.activity, k, tc.created, tc.updated, tc.skipped)
		}
	}
}

func TestReplacedLegCounts(t *testing.T) {
	for _, tc := range []struct {
		name             string
		legs             int
		replaced         bool
		updated, skipped int
	}{
		{"unsplit", 0, true, 1, 0},
		{"all_legs", 3, true, 3, 0},
		{"resumed", 3, false, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &importer.MultisportResult{Status: "replaced", RecordingReplaced: tc.replaced, Unsplit: tc.legs == 0}
			for range tc.legs {
				m.Children = append(m.Children, &importer.ActivityResult{Status: "replaced"})
			}
			var result ImportResult
			result.ReportMultisport(t.Context(), &database.ImportTracker{}, m)
			if result.Updated != tc.updated || result.Skipped != tc.skipped || result.Imported != 0 {
				t.Errorf("counts = %+v, want %d updated and %d skipped", result, tc.updated, tc.skipped)
			}
		})
	}
}
