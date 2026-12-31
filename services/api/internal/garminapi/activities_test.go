package garminapi

import (
	"archive/zip"
	"bytes"
	"errors"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSearchQuery(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	date := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		search ActivitySearch
		want   string
	}{
		{"least", ActivitySearch{Limit: 1}, "start=0&limit=1&sortOrder=desc&excludeChildren=true"},
		{"everything", ActivitySearch{
			Start: 400, Limit: MaxPage, SortBy: "distance", Ascending: true, WithLegs: true, Favorite: new(false), Text: "a & b",
			Type: "cycling", SubType: "gravel_cycling", ExcludedSubTypes: []string{"x", "y"}, EventType: "race", RequiredFields: []string{"distance"},
			From: date, To: date.AddDate(1, 0, 0),
			MinDistance: n(0), MaxDistance: n(2), MinDuration: n(3), MaxDuration: n(4), MinElapsed: n(5), MaxElapsed: n(6),
			MinElevation: n(7), MaxElevation: n(8), MinAvgPower: n(9), MinMaxDepth: n(10), MaxMaxDepth: n(11), MinBottomTime: n(12), MaxBottomTime: n(13),
			DecompressionDive: new(false), StartArea: &Area{North: 10.5, East: 0, South: -1, West: -0.25},
		}, "start=400&limit=200&sortBy=distance&sortOrder=asc&excludeChildren=false&favorite=0&search=a+%26+b" +
			"&activityType=cycling&activitySubType=gravel_cycling&excludedActivitySubType=x&excludedActivitySubType=y&eventType=race&requiredField=distance" +
			"&startDate=2026-03-01&endDate=2027-03-01&minDistance=0&maxDistance=2&minDuration=3&maxDuration=4&minElapsedDuration=5&maxElapsedDuration=6" +
			"&minElevation=7&maxElevation=8&minAvgPower=9&lowerMaxDepth=10&upperMaxDepth=11&minBottomTime=12&maxBottomTime=13&decoDive=false" +
			"&upperLatitude=10.5&rightLongitude=0&lowerLatitude=-1&leftLongitude=-0.25"},
	} {
		got, err := tc.search.query()
		want, _ := url.ParseQuery(tc.want)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v (%v)\nwant %v", tc.name, got, err, want)
		}
	}
	if n := reflect.TypeFor[ActivitySearch]().NumField(); n != 29 {
		t.Errorf("%d fields: does the test name them all?", n)
	}
	for name, search := range map[string]ActivitySearch{
		"no page": {}, "long page": {Limit: MaxPage + 1}, "before the start": {Start: -1, Limit: 1},
		"end before the start": {Limit: 1, From: date, To: date.AddDate(0, 0, -1)},
	} {
		if _, err := search.query(); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSearchActivities(t *testing.T) {
	const good = `{"activityId": 9007199254740993, "startTimeLocal": "2026-03-01 08:00:00", "startTimeGMT": "2026-03-01 07:00:00", "distance": null}`
	for _, tc := range []struct {
		name, answer     string
		usable, unusable int
		want             error
	}{
		{name: "end", answer: `[]`},
		{name: "one", answer: `[` + good + `]`, usable: 1},
		{name: "without ID, start or content", answer: `[` + good + `, {"startTimeLocal": "2026-03-01 08:00:00"}, {"activityId": 1, "startTimeLocal": null}, null]`, usable: 1, unusable: 3},
		{name: "nothing usable", answer: `[{"activityId": 1}]`, want: ErrUnexpected},
		{name: "page", answer: `<html>`, want: ErrUnexpected},
		{name: "more than asked for", answer: `[` + strings.Repeat(good+`,`, 10) + good + `]`, want: ErrUnexpected},
	} {
		s := open(t, answering(tc.answer))
		page, err := s.SearchActivities(t.Context(), ActivitySearch{Limit: 10})
		if !errors.Is(err, tc.want) || len(page.Activities) != tc.usable || page.Unusable != tc.unusable {
			t.Errorf("%s: %d activities, %d unusable, %v", tc.name, len(page.Activities), page.Unusable, err)
		}
		if tc.usable > 0 && (*page.Activities[0].ActivityID != 9007199254740993 || page.Activities[0].Distance != nil) {
			t.Errorf("%s: %+v", tc.name, page.Activities[0])
		}
	}
}

func archiveOf(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		f, err := w.Create(files[i])
		if err == nil {
			_, err = f.Write([]byte(files[i+1]))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestActivityFile(t *testing.T) {
	const limit = 4096
	damaged := archiveOf(t, "a.fit", strings.Repeat("content", 10))
	damaged[45] ^= 0xff // inside the compressed content
	many := make([]string, 0, 2*(maxArchiveEntries+1))
	for range maxArchiveEntries + 1 {
		many = append(many, "a.txt", "")
	}
	for _, tc := range []struct {
		name    string
		archive []byte
		file    string
		want    error
	}{
		{"one", archiveOf(t, "123_ACTIVITY.fit", "content"), "123_ACTIVITY.fit", nil},
		{"with other files", archiveOf(t, "folder/", "", "folder/readme.txt", "x", `folder\a.GPX`, "content"), "a.GPX", nil},
		{"empty", archiveOf(t), "", ErrNoRecording},
		{"no recording", archiveOf(t, "readme.txt", "x"), "", ErrNoRecording},
		{"two", archiveOf(t, "a.fit", "1", "b.tcx", "2"), "", ErrSeveralRecordings},
		{"damaged content", damaged, "", ErrDamagedArchive},
		{"no archive", []byte("<html>"), "", ErrUnexpected},
		{"nothing", nil, "", ErrUnexpected},
		{"cut", archiveOf(t, "a.fit", "content")[:60], "", ErrDamagedArchive},
		{"unpacks to much more", archiveOf(t, "a.fit", strings.Repeat("0", 1<<20)), "", ErrTooLarge},
		{"many files", archiveOf(t, many...), "", ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			max := int64(limit)
			if tc.name == "many files" {
				max = 1 << 20
			}
			s := open(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.String() != "/download-service/files/activity/9007199254740993" {
					t.Errorf("asked for %s", r.URL)
				}
				_, _ = w.Write(tc.archive)
			})
			got, err := s.ActivityFile(t.Context(), 9007199254740993, max)
			if !errors.Is(err, tc.want) || got.Name != tc.file || err == nil && string(got.Data) != "content" {
				t.Errorf("%q with %q, %v; want %q, %v", got.Name, got.Data, err, tc.file, tc.want)
			}
		})
	}
	s := open(t, answering(strings.Repeat("x", limit+1)))
	if _, err := s.ActivityFile(t.Context(), 1, limit); !errors.Is(err, ErrTooLarge) {
		t.Errorf("large archive: %v", err)
	}
	for _, limit := range []int64{-1, 0, math.MaxInt64} {
		if _, err := s.ActivityFile(t.Context(), 1, limit); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
	s = open(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if _, err := s.ActivityFile(t.Context(), 1, limit); !errors.Is(err, ErrNoRecording) {
		t.Errorf("no content: %v", err)
	}
}
