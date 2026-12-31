package bestefforts

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEveryRecordGroupHasPlausibilityLimits(t *testing.T) {
	groups := map[string]bool{}
	for _, group := range RecordGroups() {
		groups[group.Key] = true
		limits, ok := effortLimits[group.Key]
		if !ok {
			t.Errorf("record group %q has no limits", group.Key)
			continue
		}
		for _, cat := range group.Categories {
			if cat.DistanceM > 0 && limits.distance == (paceLimit{}) {
				t.Errorf("%s/%s has no distance limit", group.Key, cat.Key)
			}
			if (cat.ElevationM > 0 || cat.Key == "sup_most_elevation") && limits.elevation == (paceLimit{}) {
				t.Errorf("%s/%s has no elevation limit", group.Key, cat.Key)
			}
		}
	}
	for key := range effortLimits {
		if !groups[key] {
			t.Errorf("limits for unknown record group %q", key)
		}
	}
}

// Times close to the best ones ever reached by humans stay plausible, times
// that only a vehicle or a faulty sensor reaches do not.
func TestPlausibilityLimits(t *testing.T) {
	for _, tc := range []struct {
		group      string
		elevation  bool
		amount     float64
		seconds    float64
		plausible  bool
		occurrence string
	}{
		{"running", false, 400, 43, true, "elite 400 m"},
		{"running", false, 5000, 755, true, "elite 5 km"},
		{"running", false, 42195, 7200, true, "elite marathon"},
		{"running", false, 5000, 300, false, "5 km in a car"},
		{"running_trail", false, 1000, 60, false, "1 km at 60 km/h"},
		{"cycling", false, 10000, 480, true, "10 km downhill at 75 km/h"},
		{"cycling", false, 100000, 6300, true, "100 km in a fast group"},
		{"cycling", false, 20000, 720, false, "20 km on a motorway"},
		{"hiking", false, 5000, 1500, true, "hike with a run at 12 km/h"},
		{"hiking", false, 10000, 900, false, "10 km in a car"},
		{"swim_pool", false, 50, 20, true, "elite 50 m"},
		{"swim_pool", false, 100, 34, true, "100 m with fins"},
		{"swim_pool", false, 100, 20, false, "miscounted lengths"},
		{"swim_ow", false, 1000, 100, false, "motor boat"},
		{"running", true, 1000, 1730, true, "elite vertical kilometre"},
		{"hiking", true, 1000, 420, false, "cable car"},
		{"cycling", true, 500, 900, true, "elite climbing rate"},
		{"cycling", true, 500, 120, false, "500 m in two minutes"},
	} {
		limits := effortLimits[tc.group].distance
		if tc.elevation {
			limits = effortLimits[tc.group].elevation
		}
		if got := !limits.exceeded(tc.amount, tc.seconds); got != tc.plausible {
			t.Errorf("%s (%s): plausible = %t, want %t", tc.occurrence, tc.group, got, tc.plausible)
		}
	}
}

func TestImplausibleEffortsAreMarked(t *testing.T) {
	// Half an hour at 3 m/s, then a drive at 25 m/s with the watch running.
	points, _ := recording(
		leg{seconds: 1800, climbMS: 0, speedMS: 3},
		leg{seconds: 600, climbMS: 1.5, speedMS: 25},
	)
	info := ActivityInfo{SportType: "running", StartedAt: rideStart, ElapsedTimeS: 2400, DistanceM: 20400, ElevationGainM: 900}
	got := effortsByCategory(info, points)
	for category, want := range map[string]bool{
		"dist_5km":             true,
		"elev_500hm":           true,
		"sup_longest_distance": true,
		"sup_longest_duration": false,
	} {
		record, ok := got[category]
		if !ok {
			t.Errorf("%s is missing", category)
		} else if record.Suspicious != want {
			t.Errorf("%s: suspicious = %t, want %t", category, record.Suspicious, want)
		}
	}

	points, _ = recording(leg{seconds: 3600, climbMS: 0.2, speedMS: 3})
	info.ElapsedTimeS, info.DistanceM, info.ElevationGainM = 3600, 10800, 720
	for category, record := range effortsByCategory(info, points) {
		if record.Suspicious {
			t.Errorf("ordinary run: %s is suspicious", category)
		}
	}
}

// A climb is judged by its own time, not by that of the whole activity or of a
// rest before or after it.
func TestBiggestClimbIsJudgedByItsOwnTime(t *testing.T) {
	points, _ := recording(
		leg{seconds: 7200, climbMS: 0, speedMS: 1},
		leg{seconds: 600, climbMS: 0, speedMS: 0},
		leg{seconds: 420, climbMS: 2, speedMS: 5},
		leg{seconds: 3600, climbMS: 0, speedMS: 0},
		leg{seconds: 7200, climbMS: 0.1, speedMS: 1},
	)
	info := ActivityInfo{SportType: "hiking", StartedAt: rideStart, ElapsedTimeS: 19020, ElevationGainM: 1560}
	for name, tc := range map[string]struct {
		climb Climb
		want  bool
	}{
		"cable car": {Climb{StartDistanceM: 7200, EndDistanceM: 9300, GainM: 840}, true},
		"walked":    {Climb{StartDistanceM: 9300, EndDistanceM: 16500, GainM: 720}, false},
	} {
		info.Climbs = []Climb{tc.climb}
		if got := effortsByCategory(info, points)["sup_biggest_climb"]; got.Suspicious != tc.want {
			t.Errorf("%s: suspicious = %t, want %t", name, got.Suspicious, tc.want)
		}
	}
}

// A single wrong altitude does not replace the time actually needed.
func TestAltitudeJumpIsNoAscent(t *testing.T) {
	points, _ := recording(leg{seconds: 3600, climbMS: 0.2, speedMS: 3})
	for i := range points {
		if i >= 1800 {
			points[i].AltitudeM = new(*points[i].AltitudeM + 700)
		}
	}
	got := effortsByCategory(ActivityInfo{SportType: "running", StartedAt: rideStart}, points)["elev_500hm"]
	if got.ElapsedTimeS == nil || *got.ElapsedTimeS < 2499 || *got.ElapsedTimeS > 2505 || got.Suspicious {
		t.Errorf("500 m = %+v, want about 2500 s and not suspicious", got)
	}
}

// Without a recording between two points the altitude can have changed a lot.
func TestAscentDuringRecordingGapCounts(t *testing.T) {
	points := []model.StreamPointLight{
		{Time: rideStart, AltitudeM: new(500.0)},
		{Time: rideStart.Add(time.Hour), AltitudeM: new(1100.0)},
	}
	got := effortsByCategory(ActivityInfo{SportType: "hiking", StartedAt: rideStart}, points)["elev_500hm"]
	if got.ElapsedTimeS == nil || *got.ElapsedTimeS != 3600 {
		t.Errorf("500 m = %+v, want 3600 s", got)
	}
}
