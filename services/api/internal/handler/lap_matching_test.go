package handler

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Ways in meters from the finish, which is at the origin.
var (
	lapSquare400  = [][2]float64{{0, 0}, {100, 0}, {100, 100}, {0, 100}, {0, 0}}
	lapSquare1000 = [][2]float64{{0, 0}, {250, 0}, {250, 250}, {0, 250}, {0, 0}}
	lapDetour150  = [][2]float64{{0, 0}, {-75, 0}, {0, 0}}
	lapDetour2000 = [][2]float64{{0, 0}, {-500, 0}, {-500, -500}, {0, -500}, {0, 0}}
)

func lapRect(width, height float64) [][2]float64 {
	return [][2]float64{{0, 0}, {width, 0}, {width, height}, {0, height}, {0, 0}}
}

// lapRide returns the points (lat, lng) of a ride along the ways, one every 10 m.
func lapRide(ways ...[][2]float64) [][2]float64 {
	const degreesPerM = 1 / 111_319.49 // at the equator
	points := [][2]float64{{0, 0}}
	for _, way := range ways {
		for i := 1; i < len(way); i++ {
			from, to := way[i-1], way[i]
			steps := int(max(math.Abs(to[0]-from[0]), math.Abs(to[1]-from[1])) / 10)
			for step := 1; step <= steps; step++ {
				share := float64(step) / float64(steps)
				points = append(points, [2]float64{
					(from[1] + (to[1]-from[1])*share) * degreesPerM,
					(from[0] + (to[0]-from[0])*share) * degreesPerM,
				})
			}
		}
	}
	return points
}

func lapStream(points [][2]float64, interval time.Duration) []database.GPSStreamPoint {
	start := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	stream := make([]database.GPSStreamPoint, len(points))
	for i, p := range points {
		stream[i] = database.GPSStreamPoint{Time: start.Add(time.Duration(i) * interval), Lat: p[0], Lng: p[1]}
	}
	return stream
}

func TestFindLaps(t *testing.T) {
	for name, tc := range map[string]struct {
		points   [][2]float64
		interval time.Duration
		courseM  float64
		wantM    []float64
	}{
		"three laps":                                {lapRide(lapSquare400, lapSquare400, lapSquare400), time.Second, 400, []float64{400, 400, 400}},
		"way there and back":                        {lapRide([][2]float64{{-300, 0}, {0, 0}}, lapSquare400, [][2]float64{{0, 0}, {-300, 0}}), time.Second, 400, []float64{400}},
		"detour past the finish is no lap":          {lapRide(lapDetour150), time.Second, 1000, nil},
		"short return does not split a lap":         {lapRide(lapDetour150, lapSquare1000), time.Second, 1000, []float64{1150}},
		"after a way that is too long":              {lapRide(lapSquare400, lapDetour2000, lapSquare400), time.Second, 400, []float64{400, 400}},
		"laps of 150 m":                             {lapRide(lapRect(45, 30), lapRect(45, 30), lapRect(45, 30)), time.Second, 150, []float64{150, 150, 150}},
		"faster than five seconds":                  {lapRide(lapSquare400, lapSquare400), 100 * time.Millisecond, 400, nil},
		"course of unknown length":                  {lapRide(lapSquare400, lapSquare400), time.Second, 0, nil},
		"one pass":                                  {lapRide([][2]float64{{0, 0}, {500, 0}}), time.Second, 400, nil},
		"three laps although one was much too long": {lapRide(lapSquare1000, lapSquare1000, lapDetour2000, lapSquare1000), time.Second, 1000, []float64{1000, 1000, 1000}},
	} {
		t.Run(name, func(t *testing.T) {
			stream := lapStream(tc.points, tc.interval)
			laps := newFinishRide(stream, 0, 0).laps(tc.courseM)
			if len(laps) != len(tc.wantM) {
				t.Fatalf("laps = %+v, want %d", laps, len(tc.wantM))
			}
			for i, l := range laps {
				if got := estimateSubTrackLength(stream[l.start : l.end+1]); math.Abs(got-tc.wantM[i]) > 15 {
					t.Errorf("lap %d = %.0f m, want %.0f m", i, got, tc.wantM[i])
				}
			}
		})
	}
}

// lapRecording is a ride with one point a second. Its position is in meters
// east and north of the finish.
type lapRecording struct {
	stream []database.GPSStreamPoint
	now    time.Time
	x, y   float64
}

func newLapRecording() *lapRecording {
	return newLapRecordingAt(0, 0)
}

func newLapRecordingAt(eastM, northM float64) *lapRecording {
	r := &lapRecording{now: time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC), x: eastM, y: northM}
	r.add(0, 0)
	return r
}

func (r *lapRecording) add(offEastM, offNorthM float64) {
	const degreesPerM = 1 / 111_319.49
	r.stream = append(r.stream, database.GPSStreamPoint{Time: r.now, Lat: (r.y + offNorthM) * degreesPerM, Lng: (r.x + offEastM) * degreesPerM})
}

// to goes on along the way at a speed.
func (r *lapRecording) to(speedMs float64, way ...[2]float64) *lapRecording {
	for _, p := range way {
		fromX, fromY := r.x, r.y
		steps := int(math.Round(math.Hypot(p[0]-fromX, p[1]-fromY) / speedMs))
		for step := 1; step <= steps; step++ {
			share := float64(step) / float64(steps)
			r.x, r.y = fromX+(p[0]-fromX)*share, fromY+(p[1]-fromY)*share
			r.now = r.now.Add(time.Second)
			r.add(0, 0)
		}
	}
	return r
}

// stand stays for the seconds. The position wanders up to the meters east and
// north of the place and is back every two minutes.
func (r *lapRecording) stand(seconds int, wanderM float64) *lapRecording {
	for second := 1; second <= seconds; second++ {
		r.now = r.now.Add(time.Second)
		r.add(wanderM*math.Sin(2*math.Pi*float64(second)/40), wanderM*math.Sin(2*math.Pi*float64(second)/60))
	}
	return r
}

// off records one point at a distance east of the place.
func (r *lapRecording) off(eastM float64) *lapRecording {
	r.now = r.now.Add(time.Second)
	r.add(eastM, 0)
	return r
}

// pause records nothing for the seconds and goes on at a distance east of the place.
func (r *lapRecording) pause(seconds int, onM float64) *lapRecording {
	r.now = r.now.Add(time.Duration(seconds) * time.Second)
	r.x += onM
	r.add(0, 0)
	return r
}

// lapsWithStops rides 400 m at 5 m/s three times and stops at a distance after the finish each time.
func lapsWithStops(afterFinishM float64, stop func(*lapRecording)) []database.GPSStreamPoint {
	r := newLapRecording()
	for range 3 {
		if afterFinishM >= 0 {
			stop(r.to(5, [2]float64{afterFinishM, 0}))
			r.to(5, lapSquare400[1:]...)
		} else {
			stop(r.to(5, lapSquare400[1:4]...).to(5, [2]float64{0, -afterFinishM}))
			r.to(5, [2]float64{0, 0})
		}
	}
	return r.to(5, [2]float64{50, 0}).stream
}

// A lap goes from finish to finish. Only the time spent standing there does not count.
func TestLapsWithoutTheTimeStandingAtTheFinish(t *testing.T) {
	for _, afterFinishM := range []float64{-20, -10, 0, 10, 20} {
		for name, stop := range map[string]func(*lapRecording){
			"still for two minutes":               func(r *lapRecording) { r.stand(120, 0) },
			"wandering for two minutes":           func(r *lapRecording) { r.stand(120, 2.5) },
			"wandering more for six minutes":      func(r *lapRecording) { r.stand(360, 5.5) },
			"wandering far for sixteen minutes":   func(r *lapRecording) { r.stand(960, 11) },
			"recording paused for half a minute":  func(r *lapRecording) { r.pause(30, 0) },
			"recording paused for five minutes":   func(r *lapRecording) { r.pause(300, 0) },
			"still, paused and still for a while": func(r *lapRecording) { r.stand(10, 0).pause(100, 0).stand(10, 0) },
		} {
			t.Run(fmt.Sprintf("%s %.0f m after the finish", name, afterFinishM), func(t *testing.T) {
				ride := newFinishRide(lapsWithStops(afterFinishM, stop), 0, 0)
				laps := ride.laps(400)
				if len(laps) != 3 {
					t.Fatalf("laps = %+v, want 3", laps)
				}
				for i, l := range laps {
					if seconds := ride.elapsedSeconds(l); seconds < 75 || seconds > 85 {
						t.Errorf("lap %d = %d s, want about 80 s", i, seconds)
					}
					if lengthM := estimateSubTrackLength(ride.points(l)); lengthM < 390 || lengthM > 410 {
						t.Errorf("lap %d = %.0f m, want about 400 m", i, lengthM)
					}
				}
			})
		}
	}
}

// A ride stands where it stays for a minute within 5 m of one place, for three
// minutes within 10 m or for ten minutes within 20 m, and where the recording
// pauses for 20 seconds and goes on within 5 m. The place is within 30 m of the finish.
func TestStandsNearTheFinish(t *testing.T) {
	// past rides from 50 m west of a place to 50 m east of it and stops there.
	past := func(northM float64, stop func(*lapRecording)) []database.GPSStreamPoint {
		r := newLapRecordingAt(-50, northM).to(5, [2]float64{0, northM})
		stop(r)
		return r.to(5, [2]float64{r.x + 50, northM}).stream
	}
	at := func(stop func(*lapRecording)) []database.GPSStreamPoint { return past(0, stop) }
	// shaken stays for the seconds and is a distance off for one second in every 50.
	shaken := func(seconds int, offM float64) func(*lapRecording) {
		return func(r *lapRecording) {
			for ; seconds > 50; seconds -= 50 {
				r.stand(49, 0).off(offM)
			}
			r.stand(seconds, 0)
		}
	}
	// thinned keeps one point in 20.
	thinned := func(stream []database.GPSStreamPoint) []database.GPSStreamPoint {
		var kept []database.GPSStreamPoint
		for i := 0; i < len(stream); i += 20 {
			kept = append(kept, stream[i])
		}
		return kept
	}
	for name, tc := range map[string]struct {
		stream []database.GPSStreamPoint
		wantS  []int
	}{
		"59 seconds":               {at(func(r *lapRecording) { r.stand(59, 0) }), nil},
		"a minute":                 {at(func(r *lapRecording) { r.stand(60, 0) }), []int{60}},
		"once 4.5 m off":           {at(func(r *lapRecording) { r.stand(40, 0).off(4.5).stand(40, 0) }), []int{81}},
		"once 5.5 m off":           {at(func(r *lapRecording) { r.stand(40, 0).off(5.5).stand(40, 0) }), nil},
		"8 m off for 179 s":        {at(shaken(179, 8)), nil},
		"8 m off for 3 minutes":    {at(shaken(180, 8)), []int{180}},
		"once 9.5 m off":           {at(func(r *lapRecording) { r.stand(100, 0).off(9.5).stand(100, 0) }), []int{201}},
		"once 10.5 m off":          {at(func(r *lapRecording) { r.stand(100, 0).off(10.5).stand(100, 0) }), []int{100, 99}},
		"18 m off for 599 s":       {at(shaken(599, 18)), nil},
		"18 m off for 10 min":      {at(shaken(600, 18)), []int{600}},
		"once 19 m off":            {at(func(r *lapRecording) { r.stand(300, 0).off(19).stand(300, 0) }), []int{601}},
		"once 21 m off":            {at(func(r *lapRecording) { r.stand(300, 0).off(21).stand(300, 0) }), []int{300, 299}},
		"29 m from the finish":     {past(29, func(r *lapRecording) { r.stand(120, 0) }), []int{120}},
		"31 m from the finish":     {past(31, func(r *lapRecording) { r.stand(120, 0) }), nil},
		"paused for 19 s":          {at(func(r *lapRecording) { r.pause(19, 0) }), nil},
		"paused for 20 s":          {at(func(r *lapRecording) { r.pause(20, 0) }), []int{20}},
		"paused, on 4 m away":      {at(func(r *lapRecording) { r.pause(30, 4) }), []int{30}},
		"paused, on 6 m away":      {at(func(r *lapRecording) { r.pause(30, 6) }), nil},
		"paused 29 m away":         {past(29, func(r *lapRecording) { r.pause(30, 0) }), []int{30}},
		"paused 31 m away":         {past(31, func(r *lapRecording) { r.pause(30, 0) }), nil},
		"long pause, on 9 m away":  {at(func(r *lapRecording) { r.pause(90, 9) }), []int{90}},
		"long pause, on 11 m away": {at(func(r *lapRecording) { r.pause(90, 11) }), nil},
		"gap on the way":           {at(func(r *lapRecording) { r.pause(30, 150) }), nil},
		"three pauses in a row":    {at(func(r *lapRecording) { r.pause(25, 4).pause(25, 4).pause(25, 4) }), []int{25, 25, 25}},
		"still with few points":    {at(func(r *lapRecording) { r.pause(15, 0).pause(25, 0).pause(15, 0).pause(25, 0) }), []int{80}},
		"45 s on a slow way":       {newLapRecordingAt(-50, 0).to(0.55, [2]float64{0, 0}).stand(45, 0).to(0.55, [2]float64{50, 0}).stream, nil},
		"from the first point":     {newLapRecording().stand(120, 0).to(5, [2]float64{50, 0}).stream, []int{120}},
		"to the last point":        {newLapRecordingAt(-50, 0).to(5, [2]float64{0, 0}).stand(120, 0).stream, []int{120}},
		"0.45 m/s, few points":     {thinned(newLapRecordingAt(-50, 0).to(0.45, [2]float64{50, 0}).stream), nil},
		"0.35 m/s, few points":     {thinned(newLapRecordingAt(-50, 0).to(0.35, [2]float64{50, 0}).stream), nil},
	} {
		t.Run(name, func(t *testing.T) {
			var gotS []int
			for _, s := range standsNear(tc.stream, finishPoint{}) {
				gotS = append(gotS, int(tc.stream[s.end].Time.Sub(tc.stream[s.start].Time).Seconds()))
			}
			if !slices.Equal(gotS, tc.wantS) {
				t.Errorf("stands = %v s, want %v s", gotS, tc.wantS)
			}
		})
	}
}

// The walk into and out of a long stand counts.
func TestLapsWithTheWalkIntoAStand(t *testing.T) {
	r := newLapRecording()
	for range 3 {
		r.to(0.8, [2]float64{15, 0}).to(5, [2]float64{100, 0}, [2]float64{100, 100}, [2]float64{0, 100}, [2]float64{0, 15}).
			to(0.8, [2]float64{0, 0}).stand(960, 1)
	}
	ride := newFinishRide(r.to(0.8, [2]float64{15, 0}).to(5, [2]float64{50, 0}).stream, 0, 0)
	laps := ride.laps(400)
	if len(laps) != 3 {
		t.Fatalf("laps = %+v, want 3", laps)
	}
	for i, l := range laps {
		// 30 m at 0.8 m/s and 370 m at 5 m/s
		if seconds := ride.elapsedSeconds(l); seconds < 104 || seconds > 120 {
			t.Errorf("lap %d = %d s, want about 112 s", i, seconds)
		}
	}
}

// A stop that is short, away from the finish or no stop at all counts.
func TestLapsCountOtherStops(t *testing.T) {
	for name, tc := range map[string]struct {
		afterFinishM float64
		stop         func(*lapRecording)
		wantS        int
	}{
		"under a minute at the finish": {0, func(r *lapRecording) { r.stand(45, 0) }, 125},
		"wandering more for a while":   {0, func(r *lapRecording) { r.stand(120, 5.5) }, 200},
		"40 m from the finish":         {40, func(r *lapRecording) { r.stand(120, 0) }, 200},
		"100 m from the finish":        {100, func(r *lapRecording) { r.stand(120, 0) }, 200},
		"paused 40 m from the finish":  {40, func(r *lapRecording) { r.pause(120, 0) }, 200},
		"paused 100 m from the finish": {100, func(r *lapRecording) { r.pause(120, 0) }, 200},
		"paused for ten seconds":       {0, func(r *lapRecording) { r.pause(10, 0) }, 90},
	} {
		t.Run(name, func(t *testing.T) {
			ride := newFinishRide(lapsWithStops(tc.afterFinishM, tc.stop), 0, 0)
			if len(ride.stands) != 0 {
				t.Fatalf("stands = %+v, want none", ride.stands)
			}
			laps := ride.laps(400)
			if len(laps) != 3 {
				t.Fatalf("laps = %+v, want 3", laps)
			}
			for i, l := range laps {
				if seconds := ride.elapsedSeconds(l); seconds != tc.wantS {
					t.Errorf("lap %d = %d s, want %d s", i, seconds, tc.wantS)
				}
			}
		})
	}
}

// Someone who walks slowly past the finish or through hairpins around it does not stand there.
func TestLapsCountEverySecondWithoutAStop(t *testing.T) {
	hairpins := [][2]float64{{0, 30}, {10, 30}, {10, 0}, {20, 0}, {20, 100}, {-100, 100}, {-100, 0}, {0, 0}}
	// Nine legs of 32 m that are 6 m apart, with the finish in the middle of the fifth.
	tightHairpins := [][2]float64{
		{16, 0}, {16, 6}, {-16, 6}, {-16, 12}, {16, 12}, {16, 18}, {-16, 18}, {-16, 24}, {16, 24},
		{16, 150}, {-200, 150}, {-200, -24},
		{16, -24}, {16, -18}, {-16, -18}, {-16, -12}, {16, -12}, {16, -6}, {-16, -6}, {-16, 0}, {0, 0},
	}
	for name, tc := range map[string]struct {
		way     [][2]float64
		speedMs float64
	}{
		"straight at 1 m/s":          {lapSquare400[1:], 1},
		"straight at 0.45 m/s":       {lapSquare400[1:], 0.45},
		"straight at 0.35 m/s":       {lapSquare400[1:], 0.35},
		"hairpins at 1 m/s":          {hairpins, 1},
		"hairpins at 0.35 m/s":       {hairpins, 0.35},
		"tight hairpins at 0.45 m/s": {tightHairpins, 0.45},
		"tight hairpins at 0.4 m/s":  {tightHairpins, 0.4},
		"tight hairpins at 0.35 m/s": {tightHairpins, 0.35},
	} {
		t.Run(name, func(t *testing.T) {
			stream := newLapRecording().to(tc.speedMs, tc.way...).to(tc.speedMs, tc.way...).stream
			ride := newFinishRide(stream, 0, 0)
			if len(ride.stands) != 0 {
				t.Fatalf("stands = %+v, want none", ride.stands)
			}
			laps := ride.laps(ride.riddenM[len(stream)-1] / 2)
			if len(laps) != 2 || laps[0].start != 0 || laps[0].end != laps[1].start || laps[1].end != len(stream)-1 {
				t.Fatalf("laps = %+v, want two that follow each other from the first point to the last", laps)
			}
			if seconds := ride.elapsedSeconds(laps[0]) + ride.elapsedSeconds(laps[1]); seconds != len(stream)-1 {
				t.Errorf("laps = %d s, want %d s", seconds, len(stream)-1)
			}
		})
	}
}
