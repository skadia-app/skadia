package editor

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestClipTimerKnownLapOnly(t *testing.T) {
	start := time.Unix(1, 0)
	cut := start.Add(time.Minute)
	end := cut.Add(time.Minute)
	timing := Timing{Window: activitytime.Window{Start: start, End: end}, TCXLaps: []model.LapRecord{
		{StartTime: start, EndTime: cut, HasTimer: true, TotalTimerTimeS: 40},
		{StartTime: cut, EndTime: end},
	}}
	if got := timing.ClipTimer(start, cut); got == nil || *got != 40 {
		t.Errorf("whole retained lap timer = %v", got)
	}
	if timing.ClipTimer(cut, end) != nil || timing.ClipTimer(start, end) != nil {
		t.Fatal("missing timer became known")
	}
}

// The starts of consecutive laps count whole seconds while their timers have
// fractions. A cut must keep the timer that the import summed.
func TestClipTimerFractionalLaps(t *testing.T) {
	start := time.Date(2032, 1, 1, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		laps         int
		lap, elapsed float64
		pause        time.Duration
		knownCut     bool
	}{
		{40, 50.5, 50.5, 90 * time.Second, true},
		{10, 50.4, 50.4, 0, true},
		{5, 300.7, 300.7, 0, true},
		{40, 59, 60, 0, false},
	} {
		var sources []activitytime.Source
		var laps []model.LapRecord
		length := time.Duration(tc.elapsed * float64(time.Second))
		for i := range tc.laps {
			from := start.Add(time.Duration(i) * length)
			if i >= tc.laps/2 {
				from = from.Add(tc.pause)
			}
			from = from.Truncate(time.Second)
			exact := time.Duration(tc.lap * float64(time.Second))
			w := activitytime.Window{Start: from, End: from.Add(length), Timer: new(int(math.Round(tc.lap)))}
			sources = append(sources, activitytime.Source{Window: w, Exact: &exact})
			laps = append(laps, model.LapRecord{StartTime: w.Start, EndTime: w.End, HasTimer: true, TotalTimerTimeS: tc.lap})
		}
		w, events := activitytime.CombineRoundedLaps(sources)
		timing := Timing{Window: w, Events: events, TCXLaps: laps}
		got := timing.ClipTimer(w.Start.Add(10*time.Second), w.End)
		total := float64(tc.laps) * tc.lap
		if !tc.knownCut {
			// The total is known, but a trim inside a lap cannot locate
			// that lap's unrecorded pause.
			if w.Timer == nil || *w.Timer != int(total) || got != nil {
				t.Errorf("timer=%v after cut=%v, want total %.0f and unknown cut", w.Timer, got, total)
			}
			continue
		}
		want := total - 10
		if got == nil || math.Abs(float64(*got)-want) > 1.5 {
			value := -1
			if got != nil {
				value = *got
			}
			t.Errorf("%d laps of %.1f s: timer %d after the cut, want about %.0f", tc.laps, tc.lap, value, want)
		}
	}
}
