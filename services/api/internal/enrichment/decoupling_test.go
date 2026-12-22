package enrichment

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var decouplingStart = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

// effort builds one point per second. A negative power or a heart rate of 0
// leaves the value out.
func effort(seconds int, at func(s int) (watts, bpm int16)) []model.StreamPoint {
	pts := make([]model.StreamPoint, seconds)
	for i := range pts {
		pts[i].Time = decouplingStart.Add(time.Duration(i) * time.Second)
		watts, bpm := at(i)
		if watts >= 0 {
			pts[i].PowerW = new(watts)
		}
		if bpm > 0 {
			pts[i].HeartRate = new(bpm)
		}
	}
	return pts
}

// steady is 200 W at 125 bpm in the first and 160 bpm in the second half of
// the part after the warm-up. The warm-up itself is easier.
func steady(seconds int) func(int) (int16, int16) {
	return func(s int) (int16, int16) {
		switch {
		case s < decouplingWarmupS:
			return 100, 100
		case s < decouplingWarmupS+(seconds-decouplingWarmupS)/2:
			return 200, 125
		default:
			return 200, 160
		}
	}
}

// alternating switches between 200 W plus and minus swing.
func alternating(swing, blockS int16) func(int) (int16, int16) {
	return func(s int) (int16, int16) {
		if s/int(blockS)%2 == 0 {
			return 200 + swing, 130
		}
		return 200 - swing, 130
	}
}

// halves is 200 W in the first half after the warm-up of an hour.
func halves(second int16) func(int) (int16, int16) {
	return func(s int) (int16, int16) {
		if s < 2100 {
			return 200, 150
		}
		return second, 150
	}
}

// coasting drops the power of a steady hour to value for the last off
// seconds of every period.
func coasting(seconds, off, period int, value int16) func(int) (int16, int16) {
	base := steady(seconds)
	return func(s int) (int16, int16) {
		watts, bpm := base(s)
		if s%period >= period-off {
			watts = value
		}
		return watts, bpm
	}
}

// every keeps one point per step seconds.
func every(step int, pts []model.StreamPoint) []model.StreamPoint {
	var kept []model.StreamPoint
	for i := 0; i < len(pts); i += step {
		kept = append(kept, pts[i])
	}
	return kept
}

// pauseAt stops the recording for 15 minutes before point i.
func pauseAt(i int, pts []model.StreamPoint) []model.StreamPoint {
	for ; i < len(pts); i++ {
		pts[i].Time = pts[i].Time.Add(15 * time.Minute)
	}
	return pts
}

func TestAerobicDecoupling(t *testing.T) {
	const hour = 3600
	const shortest = 50 * 60
	none := math.NaN()
	hourly := func() []model.StreamPoint { return effort(hour, steady(hour)) }

	var twoRows, denserFirstHalf []model.StreamPoint
	for i, p := range hourly() {
		twoRows = append(twoRows, p, model.StreamPoint{Time: p.Time, HeartRate: p.HeartRate})
		if i < 2100 || i%3 == 0 {
			denserFirstHalf = append(denserFirstHalf, p)
		}
	}
	cases := []struct {
		name   string
		pts    []model.StreamPoint
		merged bool
		want   float64 // NaN: no value
	}{
		{"steady effort", hourly(), false, 21.875},
		{"heart rate falls", effort(hour, func(s int) (int16, int16) {
			if s < 2100 {
				return 200, 150
			}
			return 200, 125
		}), false, -20},
		{"shortest effort", effort(shortest, steady(shortest)), false, 21.875},
		{"one second too short", effort(shortest-1, steady(shortest)), false, none},
		{"halves differ by less than 10 %", effort(hour, halves(182)), false, 9},
		{"halves differ by more than 10 %", effort(hour, halves(178)), false, none},
		{"second half is much harder", effort(hour, halves(222)), false, none},
		{"normalized power below the limit", effort(hour, alternating(74, 150)), false, 0},
		{"normalized power above the limit", effort(hour, alternating(76, 150)), false, none},
		{"short freewheeling", effort(hour, coasting(hour, 3, 20, 0)), false, 21.875},
		{"longer freewheeling", effort(hour, coasting(hour, 6, 20, 0)), false, 21.875},
		{"long freewheeling makes it uneven", effort(2*hour, coasting(2*hour, 100, 200, 0)), false, none},
		{"freewheeling dropped by an earlier import", effort(2*hour, coasting(2*hour, 100, 200, -1)), false, none},
		{"missing power in a merged activity", effort(2*hour, coasting(2*hour, 100, 200, -1)), true, 20.7},
		{"only zeros", effort(hour, func(int) (int16, int16) { return 0, 130 }), false, none},
		{"no heart rate", effort(hour, func(int) (int16, int16) { return 200, 0 }), false, none},
		{"no points", nil, false, none},
		{"a second row per second without power", twoRows, false, 21.875},
		{"halves are split by time, not by points", denserFirstHalf, false, 21.875},
		{"a point every 10 seconds", every(10, effort(shortest+1, steady(shortest))), false, 21.875},
		{"a point every 20 seconds", every(20, hourly()), false, none},
		{"a pause does not count", pauseAt(1000, hourly()), false, 21.875},
		{"a pause does not shorten the warm-up", pauseAt(60, hourly()), false, 21.875},
		{"a pause does not make it long enough", pauseAt(60, effort(shortest-60, steady(shortest))), false, none},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			activityutil.FillStreamPower(c.pts, model.RecordingKind{Merged: c.merged})
			got := AerobicDecoupling(c.pts)
			switch {
			case got == nil && !math.IsNaN(c.want):
				t.Errorf("no value, want %v", c.want)
			case got != nil && !(math.Abs(*got-c.want) <= 0.3):
				t.Errorf("value = %.2f, want %v", *got, c.want)
			}
		})
	}
}

// A recording can end between two full seconds.
func TestAerobicDecoupling_EndsWithinASecond(t *testing.T) {
	const hour = 3600
	pts := effort(hour, steady(hour))
	pts[hour-1].Time = pts[hour-1].Time.Add(500 * time.Millisecond)
	if got := AerobicDecoupling(pts); got == nil {
		t.Error("no value for a steady hour")
	}
}
