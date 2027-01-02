package phototour

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
)

var morning = time.Date(2031, 5, 4, 8, 0, 0, 0, time.UTC)

func window(from, to float64) activitytime.Window {
	at := func(minute float64) time.Time { return morning.Add(time.Duration(minute * float64(time.Minute))) }
	return activitytime.Window{Start: at(from), End: at(to)}
}

// candidate is a tour with one recording, from and to in minutes from the time
// of the photo. Without away, nothing is known about the place.
func candidate(id string, from, to float64, away ...float64) Candidate {
	recording := Recording{ID: id, Window: window(from, to)}
	c := Candidate{Tour: New(id, []Recording{recording}, "UTC"), At: morning}
	if len(away) > 0 {
		c.AwayM = &away[0]
	}
	return c
}

func withPhotos(c Candidate) Candidate {
	c.Recordings[0].HasPhotos = true
	return c
}

func withPhotosAtALeg(c Candidate) Candidate {
	c.Recordings[0].Legs = []Activity{{ID: "leg", Window: c.Recordings[0].Window, HasPhotos: true}}
	return c
}

func withTrack(c Candidate) Candidate {
	c.Recordings[0].HasTrack = true
	return c
}

func ids(candidates []Candidate) string {
	var names []string
	for _, c := range candidates {
		names = append(names, c.Main.ID)
	}
	return strings.Join(names, " ")
}

func TestChoose(t *testing.T) {
	for _, tc := range []struct {
		name       string
		candidates []Candidate
		want       string // empty for a question
	}{
		{"no tour", nil, ""},
		{"first second", []Candidate{candidate("a", 0, 60)}, "a"},
		{"last second", []Candidate{candidate("a", -60, 0)}, "a"},
		{"five minutes before the start", []Candidate{candidate("a", 5, 60)}, "a"},
		{"more than five minutes before the start", []Candidate{candidate("a", 5.1, 60)}, ""},
		{"five minutes after the end", []Candidate{candidate("a", -60, -5)}, "a"},
		{"more than five minutes after the end", []Candidate{candidate("a", -60, -5.1)}, ""},
		{"running before close", []Candidate{candidate("a", 1, 60), candidate("b", -30, 60)}, "b"},
		{"two close ones", []Candidate{candidate("a", -60, -3), candidate("b", 4, 60)}, ""},
		{"short one within a long one", []Candidate{candidate("a", -240, 240), candidate("b", -30, 30)}, ""},

		{"far from the only one", []Candidate{candidate("a", -30, 30, 10_001)}, ""},
		{"at the limit of far", []Candidate{candidate("a", -30, 30, 10_000)}, "a"},
		{"far from one, no place of the other", []Candidate{candidate("a", -30, 30, 300_000), candidate("b", -10, 30)}, ""},
		{"far from one, less so from the other", []Candidate{candidate("a", -30, 30, 300_000), candidate("b", -10, 30, 4000)}, "b"},
		{"far from the running one, near one that ended", []Candidate{candidate("a", -30, 30, 300_000), candidate("b", -60, -3, 10)}, ""},
		{"near one of two", []Candidate{candidate("a", -240, 240, 501), candidate("b", -30, 30, 500)}, "b"},
		{"near one, no place of the other", []Candidate{candidate("a", -240, 240), candidate("b", -30, 30, 20)}, "b"},
		{"near both", []Candidate{candidate("a", -240, 240, 500), candidate("b", -30, 30, 20)}, ""},
		{"near none", []Candidate{candidate("a", -240, 240, 900), candidate("b", -30, 30, 600)}, ""},

		{"nearly equal, the longer one", []Candidate{candidate("a", -50, 50), candidate("b", -50, 54)}, "b"},
		{"nearly equal, the one with a track", []Candidate{withTrack(candidate("a", -50, 50)), candidate("b", -50, 54)}, "a"},
		{"nearly equal, the earlier one", []Candidate{candidate("a", -49, 51), candidate("b", -50, 50)}, "b"},
		{"equal", []Candidate{candidate("b", -50, 50), candidate("a", -50, 50)}, "a"},
		{"nearly equal, one with photos", []Candidate{withPhotos(candidate("a", -50, 50)), withTrack(candidate("b", -50, 54))}, "a"},
		{"nearly equal, both with photos", []Candidate{withPhotos(candidate("a", -50, 50)), withPhotos(candidate("b", -50, 54))}, "b"},
		{"nearly equal, the one with photos is over", []Candidate{withPhotos(candidate("a", -100, -1)), candidate("b", -100, 4)}, "a"},
		{"nearly equal to a close one", []Candidate{withPhotos(candidate("a", -100, -6)), candidate("b", -100, -4)}, "a"},
		{"share 90 percent", []Candidate{candidate("a", -50, 50), candidate("b", -50, 40)}, "a"},
		{"share less", []Candidate{candidate("a", -50, 50), candidate("b", -50, 39)}, ""},
		{"two near ones, one further away", []Candidate{candidate("a", -50, 50, 20), candidate("b", -50, 54, 30), candidate("c", -20, 40, 3000)}, "b"},
		{"only neighbours are nearly equal", []Candidate{candidate("a", -50, 50), candidate("b", -42, 58), candidate("c", -34, 66)}, ""},
		{"nearly equal, one with photos at a leg", []Candidate{withPhotosAtALeg(candidate("a", -50, 50)), candidate("b", -50, 54)}, "a"},
		{"no duration", []Candidate{candidate("a", 0, 0), candidate("b", 0, 0)}, ""},
	} {
		got := ""
		if found := Choose(tc.candidates); found != nil {
			got = found.Main.ID
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A photo without an offset is read in the time zone of each tour. A tour that
// only counts as nearly equal to another one says nothing about the time.
func TestChosenTourKnowsWhenThePhotoWasTaken(t *testing.T) {
	// readAs says that the clock was as many minutes off in the zone of the tour.
	readAs := func(c Candidate, minutes float64) Candidate {
		c.At = window(minutes, 0).Start
		return c
	}
	for _, tc := range []struct {
		name       string
		candidates []Candidate
		want       string
		minute     float64
	}{
		{"the tour that was on", []Candidate{candidate("a", -50, 54), readAs(candidate("b", -50, 50), 540)}, "a", 0},
		{"the more complete one", []Candidate{candidate("a", -50, 50), readAs(candidate("b", -50, 54), 540)}, "b", 0},
		{"the one with photos", []Candidate{candidate("a", -50, 54), readAs(withPhotos(candidate("b", -50, 50)), 540)}, "b", 0},
		{"the closest one counts", []Candidate{
			readAs(candidate("a", -100, -5), -1), readAs(candidate("b", -100, -3), -2), readAs(withPhotos(candidate("c", -100, -4)), 540),
		}, "c", -2},
		{"only a nearly equal one counts", []Candidate{
			candidate("a", -50, 50, 20), readAs(candidate("b", -10, 600, 20_000), -5), readAs(withPhotos(candidate("c", -50, 54, 20)), 540),
		}, "c", 0},
	} {
		if got := Choose(tc.candidates); got == nil || got.Main.ID != tc.want || !got.At.Equal(window(tc.minute, 0).Start) {
			t.Errorf("%s: %+v, want %s at minute %v", tc.name, got, tc.want, tc.minute)
		}
	}
}

func TestSuggest(t *testing.T) {
	got := ids(Suggest([]Candidate{
		candidate("later", -10, 30), candidate("earlier", -20, 30, 300_000), candidate("close", 7, 60),
		candidate("near", -60, -20, 500), candidate("limit", 30, 60), candidate("too late", 30.1, 60), candidate("too early", -60, -30.1),
	}))
	if want := "near earlier later close limit"; got != want {
		t.Errorf("suggested %s, want %s", got, want)
	}
	var many []Candidate
	for i := range 12 {
		many = append(many, candidate(fmt.Sprint(i), float64(20-i), 60))
	}
	if got, want := ids(Suggest(many)), "11 10 9 8 7 6 5 4 3 2"; got != want {
		t.Errorf("suggested %s, want %s", got, want)
	}
}

func TestTourOfSeveralRecordings(t *testing.T) {
	short := Recording{ID: "short", Window: window(0, 60), TimeZone: "Asia/Tokyo"}
	long := Recording{ID: "long", Window: window(90, 200), HasTrack: true}
	whole := Recording{ID: "whole", Window: window(90, 190), Legs: []Activity{
		{ID: "run", Window: window(130, 190), HasTrack: true, PlaceUnknown: true}, {ID: "swim", Window: window(90, 110)},
	}}
	tour := New("short", []Recording{long, short, whole}, "Europe/Berlin")
	if tour.Main.ID != "short" || tour.ZoneName != "Asia/Tokyo" || tour.Zone.String() != "Asia/Tokyo" {
		t.Errorf("tour = %+v", tour)
	}
	if start, end := tour.Span(); start != window(0, 200).Start || end != window(0, 200).End {
		t.Errorf("tour from %v to %v", start, end)
	}
	for minute, want := range map[float64]time.Duration{-2: 2 * time.Minute, 0: 0, 70: 10 * time.Minute, 85: 5 * time.Minute, 120: 0, 203: 3 * time.Minute} {
		if got := tour.Gap(window(minute, 0).Start); got != want {
			t.Errorf("minute %v is %v away, want %v", minute, got, want)
		}
	}
	if got := strings.Join(tour.TrackIDs(), " "); got != "long swim short" {
		t.Errorf("tracks of %s", got)
	}

	// The main recording is not shown.
	tour = New("gone", []Recording{short, whole}, "Europe/Berlin")
	if tour.Main.ID != "whole" || tour.ZoneName != "Europe/Berlin" {
		t.Errorf("tour = %+v, want the recording with a track, in the time zone of the account", tour)
	}
	for minute, want := range map[float64]string{80: "swim", 100: "swim", 119: "swim", 120: "swim", 121: "run", 150: "run", 300: "run"} {
		if got := tour.ActivityAt(window(minute, 0).Start).ID; got != want {
			t.Errorf("minute %v belongs to %s, want %s", minute, got, want)
		}
	}
}

// What NearlyEqualStarts leaves out is not nearly equal.
func TestNearlyEqualStarts(t *testing.T) {
	tour := candidate("a", 0, 100).Tour
	starts := tour.NearlyEqualStarts()
	found := 0
	for from := -30.0; from <= 30; from++ {
		for to := 60.0; to <= 140; to++ {
			other := candidate("b", from, to).Tour
			if nearlyEqual(tour, other) != nearlyEqual(other, tour) {
				t.Fatalf("%v to %v: not the same both ways", from, to)
			}
			if !nearlyEqual(tour, other) {
				continue
			}
			found++
			if start, _ := other.Span(); start.Before(starts.From) || start.After(starts.Until) {
				t.Errorf("%v to %v is nearly equal, but starts outside %v", from, to, starts)
			}
		}
	}
	if found == 0 {
		t.Error("nothing is nearly equal")
	}
}
