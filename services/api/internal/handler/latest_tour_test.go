package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type tourAnswer struct {
	Tour *struct {
		model.ActivitySummary
		WithoutLifts  model.WithoutLifts `json:"without_lifts"`
		MaxElevationM *float64           `json:"max_elevation_m"`
		Lines         [][][]*float64     `json:"lines"`
	} `json:"tour"`
}

func (f *tourFixture) latest(user string) tourAnswer {
	f.t.Helper()
	var answer tourAnswer
	f.call(f.h.GetLatestTour, user, http.MethodGet, "", &answer)
	return answer
}

func (f *tourFixture) wantLatest(user, id, why string) {
	f.t.Helper()
	if got := f.latest(user); got.Tour == nil || got.Tour.ID != id {
		f.t.Fatalf("%s: got %+v, want %s", why, got.Tour, id)
	}
}

// The newest activity with a track covered outside is shown, whatever is newer.
func TestGetLatestTour_Selection(t *testing.T) {
	f := newTourFixture(t)
	user, other := f.user(), f.user()
	const line = "LINESTRING(10 50, 10.01 50.01, 10.02 50)"

	if got := f.latest(user); got.Tour != nil {
		t.Fatalf("new account: %+v", got.Tour)
	}
	oldest := f.activity(user, 0, "")
	f.track(oldest, line)
	// Left out of the statistics, but still on the list.
	excluded := f.activity(user, 10, "exclude_from_totals = true")
	f.track(excluded, line)
	f.wantLatest(user, excluded, "excluded from statistics")

	// A group stands for its primary recording, here one without a track.
	primary, secondary := f.activity(user, 20, ""), f.activity(user, 20, "")
	f.track(secondary, line)
	ctx := dbaccount.As(t.Context(), user)
	if _, err := f.h.DB.CreateRecordingGroup(ctx, user, []string{primary, secondary}, primary, ""); err != nil {
		t.Fatal(err)
	}
	f.wantLatest(user, excluded, "group whose primary recording has no track")

	f.track(f.activity(user, 30, "is_virtual = true"), line)
	f.track(f.activity(user, 31, "is_indoor = true"), line)
	f.activity(user, 32, "") // marked as having GPS, without a track
	f.track(f.activity(user, 33, ""), "LINESTRING EMPTY")
	f.activity(user, 34, "sport_type = 'strength_training', has_gps = false")
	f.track(f.activity(other, 40, ""), line)
	f.wantLatest(user, excluded, "newer ones without a track outside")

	f.track(primary, line)
	f.wantLatest(user, primary, "group whose primary recording has a track")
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
	if tour.MaxElevationM == nil || *tour.MaxElevationM < 899.9 {
		t.Errorf("highest point %v", tour.MaxElevationM)
	}
	net := tour.WithoutLifts
	if !net.Deducted || *net.DistanceM != 8000 || *net.ElevationGainM != 400 || *net.ElevationLossM != 650 {
		t.Errorf("without lifts %+v (%v, %v, %v)", net, *net.DistanceM, *net.ElevationGainM, *net.ElevationLossM)
	}

	f.exec(`UPDATE activities SET exclude_lift_subtraction = true WHERE id = $1`, whole)
	if net := f.latest(user).Tour.WithoutLifts; net.Deducted || *net.ElevationGainM != 700 {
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
