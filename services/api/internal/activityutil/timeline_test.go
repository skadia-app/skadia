package activityutil

import (
	"slices"
	"testing"
	"time"
)

type timelinePoint struct {
	at    time.Duration
	value *int16
}

func timelineValue(p *timelinePoint) (time.Time, *int16) {
	return time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC).Add(p.at), p.value
}

func TestTimeline(t *testing.T) {
	at := func(seconds float64, value int16) timelinePoint {
		return timelinePoint{time.Duration(seconds * float64(time.Second)), &value}
	}
	missing := func(seconds float64) timelinePoint {
		return timelinePoint{at: time.Duration(seconds * float64(time.Second))}
	}
	cases := map[string]struct {
		points  []timelinePoint
		want    Timeline
		seconds []float64
	}{
		"empty": {},
		"sample holds until the next one": {
			points:  []timelinePoint{at(0, 100), at(3, 200)},
			want:    Timeline{{0, 3000, 100, false, 0}, {3000, 4000, 200, false, 1}},
			seconds: []float64{100, 100, 100, 200},
		},
		"pause leaves a gap after the hold": {
			points: []timelinePoint{at(0, 100), at(12, 200)},
			want: Timeline{
				{0, 10_000, 100, false, 0}, {10_000, 12_000, 0, true, 0}, {12_000, 13_000, 200, false, 1},
			},
			seconds: []float64{100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 200},
		},
		"dropout continues the sample before it": {
			points:  []timelinePoint{missing(0), at(1, 100), missing(2)},
			want:    Timeline{{0, 1000, 0, true, 0}, {1000, 2000, 100, false, 1}, {2000, 3000, 100, false, 2}},
			seconds: []float64{100, 100},
		},
		"no value at all": {
			points: []timelinePoint{missing(0), missing(1)},
		},
		"rows of one time are one sample": {
			points:  []timelinePoint{missing(0), at(0, 100), at(0, 0), at(1, 200)},
			want:    Timeline{{0, 1000, 100, false, 0}, {1000, 2000, 200, false, 3}},
			seconds: []float64{100, 200},
		},
		"several samples per second": {
			points: []timelinePoint{at(0, 100), at(0.5, 300), at(1, 200)},
			want: Timeline{
				{0, 500, 100, false, 0}, {500, 1000, 300, false, 1}, {1000, 2000, 200, false, 2},
			},
			seconds: []float64{100, 200},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			line := NewTimeline(c.points, timelineValue)
			if !slices.Equal(line, c.want) {
				t.Errorf("timeline = %+v, want %+v", line, c.want)
			}
			var seconds []float64
			for _, v := range line.Seconds() {
				seconds = append(seconds, v)
			}
			if !slices.Equal(seconds, c.seconds) {
				t.Errorf("seconds = %v, want %v", seconds, c.seconds)
			}
		})
	}
}
