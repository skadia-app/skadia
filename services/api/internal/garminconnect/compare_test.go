package garminconnect

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
)

var ride = time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)

// entry took half an hour with breaks and began offset seconds after ride.
func entry(id int64, offset int) garminapi.Activity {
	at := ride.Add(time.Duration(offset) * time.Second)
	return garmintest.Activity(id, 1, "cycling", at.Add(2*time.Hour).Format(time.DateTime), at.Format(time.DateTime), 1800)
}

func recording(id string, garminID int64, offset, seconds int) database.StoredRecording {
	start := ride.Add(time.Duration(offset) * time.Second)
	return database.StoredRecording{ActivityID: id, GarminID: garminID, Start: start, End: start.Add(time.Duration(seconds) * time.Second)}
}

// deletion is that of a recording that began offset seconds after ride.
func deletion(offset int) database.DeletedTimes {
	r := recording("", 0, offset, 1800)
	return database.DeletedTimes{Start: r.Start, End: r.End, DeletedAt: decided}
}

var decided = ride.AddDate(0, 1, 0)

func TestCompare(t *testing.T) {
	unfinished := recording("a", 1, 0, 1800)
	unfinished.Unfinished = true
	withoutFile := database.StoredRecording{ActivityID: "a"}
	timeless := entry(1, 0)
	timeless.StartTimeGMT = ""
	endless := entry(1, 0)
	endless.ElapsedDuration = nil

	for _, tc := range []struct {
		name    string
		list    []garminapi.Activity
		known   database.GarminKnown
		want    []state
		linked  map[int64]string
		deleted []int64
		settled []int64
	}{
		{name: "nothing known", list: []garminapi.Activity{entry(1, 0)}, want: []state{missing}},
		{name: "same ID", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 1, 9000, 60)}}, want: []state{present}},
		{name: "linked", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{withoutFile}, Linked: map[int64]string{1: "a"}}, want: []state{present}},
		{name: "linked to an activity that is gone", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Linked: map[int64]string{1: "a"}}, want: []state{missing}},
		{name: "interrupted import", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{unfinished}}, want: []state{missing}},
		{name: "linked and waiting for another file", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{unfinished}, Linked: map[int64]string{1: "a"}}, want: []state{present}},
		{name: "same times", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 77, 2, 1795)}}, want: []state{present}, linked: map[int64]string{1: "a"}},
		{name: "other start", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 0, 3, 1800)}}, want: []state{missing}},
		{name: "other duration", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 0, 0, 1806)}}, want: []state{missing}},
		{name: "no file to compare", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{withoutFile}}, want: []state{missing}},
		{name: "times unknown to Garmin", list: []garminapi.Activity{timeless, endless},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 0, 0, 1800)}, DeletedTimes: []database.DeletedTimes{deletion(0), deletion(0)}},
			want:  []state{missing, missing}},
		{name: "two activities at the same time", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 0, 0, 1800), recording("b", 0, 1, 1800)}}, want: []state{missing}},
		{name: "two entries at the same time", list: []garminapi.Activity{entry(1, 0), entry(2, 1)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 0, 0, 1800)}}, want: []state{missing, missing}},
		{name: "ID deleted", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Deleted: map[int64]bool{1: true}}, want: []state{skipped}},
		{name: "times deleted", list: []garminapi.Activity{entry(1, 0), entry(2, 3600)},
			known: database.GarminKnown{DeletedTimes: []database.DeletedTimes{deletion(1)}}, want: []state{skipped, missing}, deleted: []int64{1}},
		{name: "one of two at the same time deleted", list: []garminapi.Activity{entry(1, 0), entry(2, 1)},
			known: database.GarminKnown{DeletedTimes: []database.DeletedTimes{deletion(0)}}, want: []state{missing, missing}},
		{name: "both at the same time deleted", list: []garminapi.Activity{entry(1, 0), entry(2, 1)},
			known: database.GarminKnown{DeletedTimes: []database.DeletedTimes{deletion(0), deletion(1)}}, want: []state{skipped, skipped}, deleted: []int64{1, 2}},
		{name: "deleted and imported again", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 1, 0, 1800)}, Deleted: map[int64]bool{1: true}, DeletedTimes: []database.DeletedTimes{deletion(0)}},
			want:  []state{present}},
		{name: "wanted after the deletion", list: []garminapi.Activity{entry(1, 0), timeless},
			known: database.GarminKnown{Wanted: map[int64]time.Time{1: decided.Add(time.Second)}, DeletedTimes: []database.DeletedTimes{deletion(0)}},
			want:  []state{missing, missing}},
		{name: "deleted after it was wanted", list: []garminapi.Activity{entry(1, 0), entry(2, 3600)},
			known: database.GarminKnown{Wanted: map[int64]time.Time{1: decided.Add(-time.Second), 2: decided.Add(-time.Second)}, Deleted: map[int64]bool{2: true}, DeletedTimes: []database.DeletedTimes{deletion(0)}},
			want:  []state{skipped, skipped}, deleted: []int64{1, 2}},
		{name: "wanted and there", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 0, 0, 1800)}, Wanted: map[int64]time.Time{1: decided}},
			want:  []state{present}, linked: map[int64]string{1: "a"}},
		{name: "failed for good, for now and long ago", list: []garminapi.Activity{entry(1, 0), entry(2, 3600), entry(3, 7200)},
			known: database.GarminKnown{Failed: map[int64]time.Time{1: {}, 2: decided.Add(time.Second), 3: decided}}, want: []state{failed, failed, missing}},
		{name: "failed and there", list: []garminapi.Activity{entry(1, 0), entry(2, 3600)},
			known: database.GarminKnown{Recordings: []database.StoredRecording{recording("a", 1, 0, 1800), recording("b", 0, 3600, 1800)}, Failed: map[int64]time.Time{1: {}, 2: {}}},
			want:  []state{present, present}, linked: map[int64]string{2: "b"}, settled: []int64{1, 2}},
		{name: "failed and no longer in the list", list: []garminapi.Activity{entry(1, 0)},
			known: database.GarminKnown{Failed: map[int64]time.Time{1: {}, 2: decided}}, want: []state{failed}, settled: []int64{2}},
		{name: "wanted, failed and deleted", list: []garminapi.Activity{entry(1, 0), entry(2, 3600)},
			known: database.GarminKnown{Wanted: map[int64]time.Time{1: decided.Add(-time.Second), 2: decided}, Failed: map[int64]time.Time{1: decided, 2: {}}, DeletedTimes: []database.DeletedTimes{deletion(0)}},
			want:  []state{skipped, failed}, deleted: []int64{1}, settled: []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compare(tc.list, &tc.known, decided)
			slices.Sort(got.settled)
			if !slices.Equal(got.states, tc.want) || !maps.Equal(got.linked, tc.linked) || !slices.Equal(got.deleted, tc.deleted) || !slices.Equal(got.settled, tc.settled) {
				t.Errorf("got %+v, want %v, linked %v, deleted %v, settled %v", got, tc.want, tc.linked, tc.deleted, tc.settled)
			}
		})
	}
}
