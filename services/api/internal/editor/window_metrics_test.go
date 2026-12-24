package editor

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// windowPoints builds one point per 10 s; dist[i] < 0 leaves the cumulative
// distance of point i unset.
func windowPoints(dist ...float64) []model.StreamPoint {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	pts := make([]model.StreamPoint, len(dist))
	for i, d := range dist {
		pts[i].Time = start.Add(time.Duration(10*i) * time.Second)
		if d >= 0 {
			pts[i].DistanceM = new(d)
		}
	}
	return pts
}

func TestWindowMetricsDistance(t *testing.T) {
	cases := []struct {
		name string
		dist []float64
		rest []float64 // of the recording after the window
		want *float64
	}{
		{"every point", []float64{100, 150, 220, 300}, nil, new(200.0)},
		{"no distance at the first point", []float64{-1, 150, 220, 300}, nil, new(150.0)},
		{"no distance at the last point", []float64{100, 150, 220, -1}, nil, new(120.0)},
		{"no distance at both edges", []float64{-1, -1, 150, 220, -1}, nil, new(70.0)},
		{"without movement", []float64{100, 100, 100}, nil, new(0.0)},
		{"without movement before the start", []float64{0, 0, 0}, []float64{50, 90}, new(0.0)},
		{"recording that counts no distance", []float64{0, 0, 0}, []float64{0, 0}, nil},
		{"decreasing distance", []float64{100, 50, 20}, nil, nil},
		{"a single point with distance", []float64{-1, 150, -1}, []float64{200}, nil},
		{"no point with distance", []float64{-1, -1, -1}, []float64{200}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			recording := windowPoints(slices.Concat(c.dist, c.rest)...)
			pts := recording[:len(c.dist)]
			m, err := WindowMetrics(recording, pts, "hiking", "")
			if err != nil {
				t.Fatal(err)
			}
			if (m.DistanceM == nil) != (c.want == nil) || c.want != nil && math.Abs(*m.DistanceM-*c.want) > 1e-9 {
				t.Fatalf("distance %v, want %v", optional(m.DistanceM), optional(c.want))
			}
			var wantAvg float64
			if c.want != nil {
				wantAvg = *c.want / float64(m.ElapsedS)
			}
			if math.Abs(m.AvgSpeedMS-wantAvg) > 1e-9 {
				t.Fatalf("avg speed %v, want %v over %d s", m.AvgSpeedMS, wantAvg, m.ElapsedS)
			}
			// The recalculation after stream edits uses the same rule.
			if s := WindowStreamMetrics(recording, pts); optional(s.DistanceM) != optional(m.DistanceM) || s.AvgSpeedMS != m.AvgSpeedMS {
				t.Fatalf("WindowStreamMetrics %v/%v, WindowMetrics %v/%v", optional(s.DistanceM), s.AvgSpeedMS, optional(m.DistanceM), m.AvgSpeedMS)
			}
		})
	}
}

// optional returns the value v points to, nil without one.
func optional(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func TestWindowMetricsTooFewPoints(t *testing.T) {
	if _, err := WindowMetrics(nil, windowPoints(100), "hiking", ""); !errors.Is(err, ErrWindowTooFewPoints) {
		t.Fatalf("err %v, want ErrWindowTooFewPoints", err)
	}
}

func TestWindowMovingTimeWithoutMovementData(t *testing.T) {
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	var points []model.StreamPoint
	for _, minute := range []int{0, 1, 2, 40, 41} {
		points = append(points, model.StreamPoint{Time: start.Add(time.Duration(minute) * time.Minute), HeartRate: new(int16(100))})
	}
	window := activitytime.Window{Start: start, End: start.Add(41 * time.Minute)}
	for _, tc := range []struct {
		timer *int
		want  int
	}{{nil, 180}, {new(0), 0}, {new(300), 300}} {
		m, err := WindowMetrics(points, points, "strength_training", "")
		if err != nil {
			t.Fatal(err)
		}
		w := window
		w.Timer = tc.timer
		m.ApplyTiming(Window{}, Timing{Window: w})
		if m.MovingS != tc.want || m.ElapsedS != 2460 {
			t.Errorf("timer %v: moving %d elapsed %d, want moving %d", tc.timer, m.MovingS, m.ElapsedS, tc.want)
		}
	}
}
