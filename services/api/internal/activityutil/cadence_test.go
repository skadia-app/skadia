package activityutil

import (
	"slices"
	"testing"
)

func TestMeanCadence(t *testing.T) {
	for name, c := range map[string]struct {
		cadence []int16 // negative: no sample
		want    float64
		ok      bool
	}{
		"zeros do not count":  {[]int16{80, 0, 0, 90}, 85, true},
		"missing samples":     {[]int16{80, -1, 100}, 90, true},
		"coasting all along":  {[]int16{0, 0}, 0, false},
		"without any samples": {[]int16{-1, -1}, 0, false},
	} {
		got, ok := MeanCadence(c.cadence, func(v *int16) *int16 {
			if *v < 0 {
				return nil
			}
			return v
		})
		if got != c.want || ok != c.ok {
			t.Errorf("%s: MeanCadence = %v, %v, want %v, %v", name, got, ok, c.want, c.ok)
		}
	}
}

func TestClearIdleCadence(t *testing.T) {
	const none = -1
	for name, c := range map[string]struct{ stored, want []int16 }{
		"nothing but zeros":     {[]int16{0, none, 0}, []int16{none, none, none}},
		"coasting next to more": {[]int16{0, none, 80}, []int16{0, none, 80}},
	} {
		points := make([]*int16, len(c.stored))
		for i, v := range c.stored {
			if v != none {
				points[i] = &v
			}
		}
		ClearIdleCadence(points, func(p **int16) **int16 { return p })
		got := make([]int16, len(points))
		for i, p := range points {
			got[i] = none
			if p != nil {
				got[i] = *p
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
