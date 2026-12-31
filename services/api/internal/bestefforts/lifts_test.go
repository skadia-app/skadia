package bestefforts

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var rideStart = time.Date(2024, 6, 1, 8, 0, 0, 0, time.UTC)

// leg is a stretch of a synthetic recording with constant speeds.
type leg struct {
	seconds      int
	climbMS      float64
	speedMS      float64
	assistedLift bool
}

// recording has one point per second. It returns the times of the legs that are
// lifts.
func recording(legs ...leg) (points []model.StreamPointLight, lifts []TimeRange) {
	at, altitude, distance := rideStart, 1000.0, 0.0
	add := func() {
		points = append(points, model.StreamPointLight{Time: at, AltitudeM: new(altitude), DistanceM: new(distance)})
	}
	add()
	for _, l := range legs {
		from := at
		for range l.seconds {
			at = at.Add(time.Second)
			altitude += l.climbMS
			distance += l.speedMS
			add()
		}
		if l.assistedLift {
			lifts = append(lifts, TimeRange{Start: from, End: at})
		}
	}
	return points, lifts
}

func effortsByCategory(info ActivityInfo, points []model.StreamPointLight) map[string]BestEffortRecord {
	out := map[string]BestEffortRecord{}
	for _, record := range computeBestEffortRecords(info, points) {
		out[record.Category] = record
	}
	return out
}

func TestLiftsDoNotCountInBestEfforts(t *testing.T) {
	// 600 m uphill on the bike in 50 minutes, down again, and 600 m in a lift
	// that needs five minutes.
	points, lifts := recording(
		leg{seconds: 3000, climbMS: 0.2, speedMS: 3},
		leg{seconds: 600, climbMS: -1, speedMS: 10},
		leg{seconds: 300, climbMS: 2, speedMS: 5, assistedLift: true},
		leg{seconds: 600, climbMS: -1, speedMS: 10},
	)
	info := ActivityInfo{
		ID: "a", UserID: "u", SportType: "cycling", StartedAt: rideStart, ElapsedTimeS: 4500,
		Climbs: []Climb{
			{StartDistanceM: 0, EndDistanceM: 9000, GainM: 600},
			{StartDistanceM: 15000, EndDistanceM: 16500, GainM: 610},
		},
	}

	without := effortsByCategory(info, points)
	if got := *without["elev_500hm"].ElapsedTimeS; got != 250 {
		t.Fatalf("500 m without known lifts took %d s, want 250", got)
	}

	info.Lifts = lifts
	got := effortsByCategory(info, points)
	if elapsed := *got["elev_500hm"].ElapsedTimeS; elapsed != 2500 {
		t.Errorf("500 m took %d s, want 2500 s on the bike", elapsed)
	}
	if record, ok := got["elev_1000hm"]; ok {
		t.Errorf("1000 m reached in %d s, but only 600 m were ridden", *record.ElapsedTimeS)
	}
	if climb := *got["sup_biggest_climb"].ValueNumeric; climb != 600 {
		t.Errorf("biggest climb = %.0f m, want the 600 m ridden", climb)
	}
}

func TestLiftDistanceDoesNotCountInDistanceBestEfforts(t *testing.T) {
	points, lifts := recording(
		leg{seconds: 3000, climbMS: 0.1, speedMS: 1},
		leg{seconds: 600, climbMS: 1, speedMS: 6, assistedLift: true},
		leg{seconds: 3000, climbMS: 0, speedMS: 1},
	)
	info := ActivityInfo{ID: "a", UserID: "u", SportType: "hiking", StartedAt: rideStart, Lifts: lifts}
	got := effortsByCategory(info, points)
	// The time of the ride goes on: 5 km on foot take 5000 s and the 600 s
	// of the lift between them.
	if elapsed := *got["dist_5km"].ElapsedTimeS; elapsed != 5600 {
		t.Errorf("5 km took %d s, want 5600", elapsed)
	}
}

// A climb that goes on above a lift keeps the part that was not in the lift.
func TestClimbAroundLiftKeepsOwnPart(t *testing.T) {
	points, lifts := recording(
		leg{seconds: 1000, climbMS: 0.2, speedMS: 2},
		leg{seconds: 300, climbMS: 2, speedMS: 5, assistedLift: true},
	)
	info := ActivityInfo{
		SportType: "cycling", StartedAt: rideStart, Lifts: lifts,
		Climbs: []Climb{{StartDistanceM: 0, EndDistanceM: 3500, GainM: 800}},
	}
	got := *effortsByCategory(info, points)["sup_biggest_climb"].ValueNumeric
	if math.Abs(got-200) > 1 {
		t.Errorf("biggest climb = %.1f m, want 200", got)
	}
}
