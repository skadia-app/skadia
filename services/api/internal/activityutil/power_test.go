package activityutil

import (
	"slices"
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

func TestMeanPower(t *testing.T) {
	cases := []struct {
		name   string
		watts  []int16
		window [2]int
		want   float64
		ok     bool
		merged bool
	}{
		{"zeros count", []int16{200, 0, 0, 200}, [2]int{0, 4}, 100, true, false},
		{"missing samples of a stream without zeros count as zero", []int16{200, -1, -1, 200}, [2]int{0, 4}, 100, true, false},
		{"missing samples next to recorded zeros are dropouts", []int16{200, -1, 0, 200}, [2]int{0, 4}, 400.0 / 3, true, false},
		{"freewheeling window", []int16{200, 0, 0, 200}, [2]int{1, 3}, 0, true, false},
		{"freewheeling window without recorded zeros", []int16{200, -1, -1, 200}, [2]int{1, 3}, 0, true, false},
		{"dropout window", []int16{200, 0, -1, -1}, [2]int{2, 4}, 0, false, false},
		{"only zeros is no measurement", []int16{0, 0, 0}, [2]int{0, 3}, 0, false, false},
		{"missing samples of a merged activity are no zeros", []int16{200, -1, -1, 100}, [2]int{0, 4}, 150, true, true},
		{"no power", []int16{-1, -1}, [2]int{0, 2}, 0, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pts := powerPoints(c.watts...)
			FillStreamPower(pts, c.merged)
			got, ok := MeanPower(pts[c.window[0]:c.window[1]], StreamPointPower)
			if got != c.want || ok != c.ok {
				t.Fatalf("MeanPower = %v, %v, want %v, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestCleanParsedZeros(t *testing.T) {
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
			cleanParsedZeros(pts, func(p *model.StreamPoint) **int16 { return &p.PowerW })
			for i := range pts {
				if got, w := pts[i].PowerW, want[i].PowerW; (got == nil) != (w == nil) || got != nil && *got != *w {
					t.Errorf("point %d = %v, want %d", i, got, c.want[i])
				}
			}
		})
	}
}

func TestFillPower(t *testing.T) {
	const none = -1
	cases := map[string]struct {
		seconds []int
		watts   []int16
		merged  bool
		want    []int16
	}{
		"missing stands for zero in an earlier import": {
			seconds: []int{0, 1, 2}, watts: []int16{200, none, 100}, want: []int16{200, 0, 100},
		},
		"dropout next to recorded zeros stays empty": {
			seconds: []int{0, 1, 2}, watts: []int16{200, none, 0}, want: []int16{200, none, 0},
		},
		"missing stays empty in a merged activity": {
			seconds: []int{0, 1, 2}, watts: []int16{200, none, 100}, merged: true, want: []int16{200, none, 100},
		},
		"rows of one time share the highest value": {
			seconds: []int{0, 0, 1, 1}, watts: []int16{none, 200, 0, 100}, want: []int16{200, 200, 100, 100},
		},
		"empty rows of one time do not add time": {
			seconds: []int{0, 0, 1, 1}, watts: []int16{200, none, none, 200}, want: []int16{200, 200, 200, 200},
		},
		"invalid value is missing": {
			seconds: []int{0, 1, 2}, watts: []int16{-5, 0, 200}, want: []int16{none, 0, 200},
		},
		"nothing but zeros is no measurement": {
			seconds: []int{0, 1}, watts: []int16{0, 0}, want: []int16{none, none},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			points := make([]model.StreamPoint, len(c.watts))
			for i, w := range c.watts {
				points[i].Time = time.Unix(int64(c.seconds[i]), 0)
				if w != none {
					points[i].PowerW = &w
				}
			}
			stored := slices.Clone(points)
			FillStreamPower(points, c.merged)
			got := make([]int16, len(points))
			for i := range points {
				got[i] = none
				if points[i].PowerW != nil {
					got[i] = *points[i].PowerW
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			// A shallow copy keeps the stored power.
			for i, w := range c.watts {
				if p := stored[i].PowerW; w != none && *p != w {
					t.Errorf("stored power of point %d changed to %d", i, *p)
				}
			}
		})
	}
}

// 65535 stands for "no value" in some recordings.
func TestFillPower_Placeholder(t *testing.T) {
	type point struct {
		at    time.Time
		watts *uint16
	}
	points := []point{
		{time.Unix(0, 0), new(uint16(200))}, {time.Unix(1, 0), new(uint16(65535))}, {time.Unix(2, 0), new(uint16(0))},
	}
	FillPower(points, func(p *point) (time.Time, **uint16) { return p.at, &p.watts }, false)
	if points[1].watts != nil || points[0].watts == nil || *points[0].watts != 200 {
		t.Errorf("points = %v, want 200, none, 0", points)
	}
}
