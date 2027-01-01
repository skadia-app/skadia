package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type tourAnswer struct {
	Tour *struct {
		model.ActivitySummary
		WithoutLifts model.WithoutLifts `json:"without_lifts"`
		Lines        [][][]*float64     `json:"lines"`
	} `json:"tour"`
	Activity *struct {
		model.ActivitySummary
		WithoutLifts model.WithoutLifts `json:"without_lifts"`
		MaxHeartRate *int               `json:"max_heart_rate"`
		Pulse        [][][2]int         `json:"pulse"`
	} `json:"activity"`
}

func (f *tourFixture) latest(user string) tourAnswer {
	f.t.Helper()
	var answer tourAnswer
	f.call(f.h.GetLatestTour, user, http.MethodGet, "", &answer)
	return answer
}

// wantLatest checks that the tour, or the activity without a track, is this one.
func (f *tourFixture) wantLatest(user, id, why string, tour bool) {
	f.t.Helper()
	got := f.latest(user)
	switch {
	case got.Tour != nil && got.Activity != nil:
		f.t.Fatalf("%s: both a tour and an activity", why)
	case tour && (got.Tour == nil || got.Tour.ID != id):
		f.t.Fatalf("%s: got %+v, want the tour %s", why, got, id)
	case !tour && (got.Activity == nil || got.Activity.ID != id):
		f.t.Fatalf("%s: got %+v, want the activity %s", why, got, id)
	}
}

// daysAgo inserts an activity that began at this hour of a day before today in UTC.
func (f *tourFixture) daysAgo(user string, days, hour int, columns string) string {
	f.t.Helper()
	now := time.Now().UTC()
	at := time.Date(now.Year(), now.Month(), now.Day()-days, hour, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if columns != "" {
		columns = ", " + columns
	}
	return f.activity(user, 0, fmt.Sprintf("started_at = '%[1]s', ended_at = timestamptz '%[1]s' + interval '1 hour'%[2]s", at, columns))
}

const tourTestLine = "LINESTRING(10 50, 10.01 50.01, 10.02 50)"

// The newest listed activity is shown, as a tour if it has a track covered outside.
func TestGetLatestTour_Selection(t *testing.T) {
	f := newTourFixture(t)
	user, other := f.user(), f.user()

	if got := f.latest(user); got.Tour != nil || got.Activity != nil {
		t.Fatalf("new account: %+v", got)
	}
	oldest := f.activity(user, 0, "")
	f.track(oldest, tourTestLine)
	// Left out of the statistics, but still on the list.
	excluded := f.activity(user, 10, "exclude_from_totals = true")
	f.track(excluded, tourTestLine)
	f.wantLatest(user, excluded, "excluded from statistics", true)

	// A group stands for its primary recording, here one without a track.
	primary, secondary := f.activity(user, 20, ""), f.activity(user, 20, "")
	f.track(secondary, tourTestLine)
	ctx := dbaccount.As(t.Context(), user)
	if _, err := f.h.DB.CreateRecordingGroup(ctx, user, []string{primary, secondary}, primary, ""); err != nil {
		t.Fatal(err)
	}
	f.wantLatest(user, primary, "group whose primary recording has no track", false)
	f.track(primary, tourTestLine)
	f.wantLatest(user, primary, "group whose primary recording has a track", true)

	for hour, tc := range []struct{ name, columns, line string }{
		{"virtual", "is_virtual = true", tourTestLine},
		{"indoor", "is_indoor = true", tourTestLine},
		{"marked as having GPS", "", ""},
		{"empty track", "", "LINESTRING EMPTY"},
		{"without GPS", "sport_type = 'strength_training', has_gps = false", ""},
	} {
		id := f.activity(user, 30+hour, tc.columns)
		if tc.line != "" {
			f.track(id, tc.line)
		}
		f.wantLatest(user, id, tc.name, false)
	}
	f.track(f.activity(other, 50, ""), tourTestLine)
	if got := f.latest(user); got.Tour != nil {
		t.Fatalf("tour of another account: %+v", got.Tour)
	}
}

// A tour of the last seven days comes before newer activities without a track.
func TestGetLatestTour_RecentTour(t *testing.T) {
	f := newTourFixture(t)
	const gym = "sport_type = 'strength_training', has_gps = false"
	tour := func(user string, days, hour int, columns string) string {
		id := f.daysAgo(user, days, hour, columns)
		f.track(id, tourTestLine)
		return id
	}

	user := f.user()
	tour(user, 8, 12, "")
	today := f.daysAgo(user, 0, 0, gym)
	old := tour(user, 7, 12, "")
	f.wantLatest(user, today, "tour seven days ago", false)
	// In the last hours of that day in UTC the next one has begun where it took place.
	f.exec(`UPDATE activities SET started_at = started_at + interval '11 hours', timezone = 'Europe/Berlin' WHERE id = $1`, old)
	f.wantLatest(user, old, "tour six days ago where it took place", true)
	six := tour(user, 6, 12, "")
	f.wantLatest(user, six, "tour six days ago", true)
	newer := tour(user, 2, 12, "timezone = 'No/Such_Zone'")
	f.wantLatest(user, newer, "newest tour", true)

	// A time in the far future is wrong, one of tomorrow may be a zone ahead.
	tour(user, -3, 12, "")
	f.daysAgo(user, -3, 13, gym)
	f.wantLatest(user, newer, "tour with a wrong time", true)
	tomorrow := tour(user, 0, 23, "")
	f.wantLatest(user, tomorrow, "tour later today", true)
}

// An activity without a track has the heart rate of its recordings.
func TestGetLatestTour_Pulse(t *testing.T) {
	f := newTourFixture(t)
	user := f.user()
	whole := f.activity(user, 0, "sport_type = 'multisport', has_gps = false, avg_heart_rate = 130, max_heart_rate = 160, moving_time_s = 1500")
	pulse := func(id string, seconds int) {
		f.exec(`INSERT INTO activity_streams (time, activity_id, heart_rate)
			SELECT a.started_at + i * interval '1 second', a.id, CASE WHEN i = 700 THEN 160 WHEN i % 7 = 0 THEN NULL ELSE 120 END
			FROM activities a, generate_series(0, $2::int) i WHERE a.id = $1`, id, seconds)
	}
	for hour, columns := range []string{"has_gps = false", "has_gps = false, sport_type = 'running'"} {
		id := f.activity(user, hour, columns)
		f.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, id, whole)
		pulse(id, 900)
	}
	got := f.latest(user).Activity
	if got == nil || got.ID != whole || got.MaxHeartRate == nil || *got.MaxHeartRate != 160 || *got.AvgHeartRate != 130 {
		t.Fatalf("got %+v", got)
	}
	if len(got.Pulse) != 2 {
		t.Fatalf("%d lines, want one per leg", len(got.Pulse))
	}
	// The second leg begins an hour later, and its first value is missing.
	if at := got.Pulse[1][0][0]; at != 3601 {
		t.Errorf("second leg begins at %d s", at)
	}
	if !slices.Contains(got.Pulse[0], [2]int{700, 160}) || len(got.Pulse[0])+len(got.Pulse[1]) > 400 {
		t.Errorf("%d and %d values, or without the highest", len(got.Pulse[0]), len(got.Pulse[1]))
	}

	without := f.activity(user, 9, "has_gps = false, sport_type = 'yoga'")
	if got := f.latest(user).Activity; got == nil || got.ID != without || len(got.Pulse) != 0 {
		t.Errorf("without heart rate: %+v", got)
	}
}

// A multisport activity has the tracks of its legs outside. The distance goes on
// over the legs, and lifts are left out of the values but not of the lines.
func TestGetLatestTour_Multisport(t *testing.T) {
	f := newTourFixture(t)
	user := f.user()
	whole := f.activity(user, 0, "sport_type = 'multisport', is_virtual = true, distance_m = 9000, elevation_gain_m = 700, elevation_loss_m = 650, moving_time_s = 3000")
	leg := func(hour int, columns string) string {
		id := f.activity(user, hour, columns)
		f.exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, id, whole)
		return id
	}
	ride := leg(0, "distance_m = 6000, elevation_gain_m = 500, elevation_loss_m = 100, lift_count = 1, lift_distance_m = 1000, lift_ascent_m = 300, lift_descent_m = 0")
	virtual := leg(1, "is_virtual = true")
	run := leg(2, "sport_type = 'running', elevation_gain_m = 200")
	f.track(ride, "LINESTRING(10 50, 10.01 50)")
	f.track(virtual, "LINESTRING(20 50, 20.01 50)")
	f.track(run, "LINESTRING(10.05 50, 10.05 50.01)")
	f.exec(`INSERT INTO activity_streams (time, activity_id, lat, lng, altitude_m, distance_m)
		SELECT a.started_at + i * interval '1 second', a.id, 50, 10 + i * 0.00001, 800 + CASE WHEN i = 700 THEN 1 ELSE sin(i / 100.0) END * 100, i * 6
		FROM activities a, generate_series(0, 1000) i WHERE a.id = $1`, ride)

	tour := f.latest(user).Tour
	if tour == nil || tour.ID != whole {
		t.Fatalf("got %+v", tour)
	}
	if len(tour.Lines) != 2 {
		t.Fatalf("%d lines, want those of the two legs outside", len(tour.Lines))
	}
	first, second := tour.Lines[0], tour.Lines[1]
	// Each line gets its share of the points by its length.
	if len(first) > 700 || len(first) < 650 || len(second) != 2 {
		t.Fatalf("%d and %d points", len(first), len(second))
	}
	if end := *first[len(first)-1][2]; end != 6000 || *second[0][2] != 6000 {
		t.Errorf("first line ends at %v m, second one begins at %v m", end, *second[0][2])
	}
	// The run has no recorded points left: its line is the stored track.
	if length := *second[1][2] - *second[0][2]; length < 1100 || length > 1125 || second[1][3] != nil {
		t.Errorf("second line has %v m and elevation %v", length, second[1][3])
	}
	if !slices.ContainsFunc(first, func(p []*float64) bool { return p[3] != nil && *p[3] > 899.9 }) {
		t.Error("the highest point is missing")
	}
	net := tour.WithoutLifts
	if !net.Deducted || net.LiftsDeducted != (model.LiftsDeducted{Distance: true, Ascent: true}) || *net.DistanceM != 8000 || *net.ElevationGainM != 400 || *net.ElevationLossM != 650 {
		t.Errorf("without lifts %+v (%v, %v, %v)", net, *net.DistanceM, *net.ElevationGainM, *net.ElevationLossM)
	}

	f.exec(`UPDATE activities SET exclude_lift_subtraction = true WHERE id = $1`, whole)
	if net := f.latest(user).Tour.WithoutLifts; net.Deducted || net.LiftsDeducted != (model.LiftsDeducted{}) || *net.ElevationGainM != 700 {
		t.Errorf("deduction switched off: %+v", net)
	}
}

func TestGetLatestTour_NeedsLogin(t *testing.T) {
	w := httptest.NewRecorder()
	(&Handler{}).GetLatestTour(w, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", w.Code)
	}
}
