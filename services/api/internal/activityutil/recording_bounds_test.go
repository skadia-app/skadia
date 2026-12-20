package activityutil

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRecordingBounds(t *testing.T) {
	base := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	section := func(from time.Duration, n int) []time.Duration {
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = from + time.Duration(i)*time.Second
		}
		return out
	}
	join := func(parts ...[]time.Duration) (all []time.Duration) {
		for _, p := range parts {
			all = append(all, p...)
		}
		return all
	}
	for _, tc := range []struct {
		name        string
		points      []time.Duration
		first, last time.Duration
	}{
		{"night between sections", join(section(0, 50), section(12*time.Hour, 50)), 0, 12*time.Hour + 49*time.Second},
		{"few points before the clock was set", join(section(-400*day, 5), section(0, 50)), 0, 49 * time.Second},
		{"few points after a clock jump", join(section(0, 50), section(400*day, 5)), 0, 49 * time.Second},
		{"joined sections weeks apart", join(section(0, 50), section(40*day, 40)), 0, 40*day + 39*time.Second},
		{"one point the day before", join(section(-day, 1), section(0, 50)), 0, 49 * time.Second},
		{"one point a day", []time.Duration{0, day, 2 * day, 3 * day, 4 * day}, day, 3 * day},
		{"two points", []time.Duration{0, 10 * time.Hour}, 0, 10 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			points := make([]model.StreamPoint, len(tc.points))
			for i, d := range tc.points {
				points[i].Time = base.Add(d)
			}
			first, last := RecordingBounds(points)
			if !first.Equal(base.Add(tc.first)) || !last.Equal(base.Add(tc.last)) {
				t.Errorf("bounds %v..%v, want %v..%v", first.Sub(base), last.Sub(base), tc.first, tc.last)
			}
		})
	}
}
