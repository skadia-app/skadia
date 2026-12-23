package importutil

import (
	"errors"
	"reflect"
	"testing"
)

// Every error of a run is counted under a reason that the account can be told.
func TestRunReportExplainsFailures(t *testing.T) {
	result := &ImportResult{Imported: 1}
	result.Fail(FailedFileUnreadable, "a.gpx", "read a.gpx: gone")
	result.Fail(FailedFileUnreadable, "b.gpx", "read b.gpx: gone")
	var report RunReport
	report.add("activities", result, errors.New("stopped"))
	report.add("profile", nil, errors.New("stopped"))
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
