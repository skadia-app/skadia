package activityutil

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// powerPoints builds one stream point per value and second; a negative value leaves the
// power unset.
func powerPoints(watts ...int16) []model.StreamPoint {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	pts := make([]model.StreamPoint, len(watts))
	for i, w := range watts {
		pts[i].Time = start.Add(time.Duration(i) * time.Second)
		if w >= 0 {
			pts[i].PowerW = new(w)
		}
	}
	return pts
}

func TestCleanParsedPower(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	// Two rows per second: 0-1, 2-3, 4-5.
	cases := []struct {
		name        string
		watts, want []int16
	}{
		{"only zeros is no measurement", []int16{0, -1, 0, 0, 0, 0}, []int16{-1, -1, -1, -1, -1, -1}},
		{"a positive sample wins over a zero at the same time", []int16{150, 0, 0, 160, 0, 0}, []int16{150, -1, -1, 160, 0, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pts, want := powerPoints(c.watts...), powerPoints(c.want...)
			for i := range pts {
				pts[i].Time = start.Add(time.Duration(i/2) * time.Second)
			}
			cleanParsedPower(pts)
			for i := range pts {
				if got, w := pts[i].PowerW, want[i].PowerW; (got == nil) != (w == nil) || got != nil && *got != *w {
					t.Errorf("point %d = %v, want %d", i, got, c.want[i])
				}
			}
		})
	}
}
