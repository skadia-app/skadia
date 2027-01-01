package database

import (
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func pulseEvery(from, to, step, rate int) []model.PulsePoint {
	var points []model.PulsePoint
	for s := from; s <= to; s += step {
		points = append(points, model.PulsePoint{Second: s, HeartRate: rate})
	}
	return points
}

func join(parts ...[]model.PulsePoint) []model.PulsePoint {
	var all []model.PulsePoint
	for _, part := range parts {
		all = append(all, part...)
	}
	return all
}

func TestPulseCurve(t *testing.T) {
	type stretch struct{ from, to, values int }
	for name, tc := range map[string]struct {
		points []model.PulsePoint
		want   []stretch
	}{
		"none":                        {nil, nil},
		"less than two minutes":       {pulseEvery(0, 119, 1, 90), nil},
		"two minutes":                 {pulseEvery(0, 120, 60, 90), []stretch{{0, 120, 3}}},
		"a minute without is no gap":  {join(pulseEvery(0, 100, 10, 90), pulseEvery(160, 200, 10, 90)), []stretch{{0, 200, 16}}},
		"more than a minute is a gap": {join(pulseEvery(0, 100, 10, 90), pulseEvery(161, 201, 10, 90)), []stretch{{0, 100, 11}, {161, 201, 5}}},
		"a single value":              {join(pulseEvery(0, 100, 10, 90), pulseEvery(500, 500, 1, 90)), []stretch{{0, 100, 11}, {500, 500, 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []stretch
			for _, line := range pulseCurve(tc.points, 400) {
				got = append(got, stretch{line[0].Second, line[len(line)-1].Second, len(line)})
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPulseCurve_Thinned(t *testing.T) {
	long := pulseEvery(0, 7200, 1, 120)
	long[3333].HeartRate = 181
	short := pulseEvery(8000, 8600, 1, 110)
	single := pulseEvery(9000, 9000, 1, 100)
	got := pulseCurve(join(long, short, single), 400)
	if len(got) != 3 {
		t.Fatalf("%d lines, want 3", len(got))
	}
	count, peak := 0, false
	for i, line := range got {
		whole := [][]model.PulsePoint{long, short, single}[i]
		if line[0] != whole[0] || line[len(line)-1] != whole[len(whole)-1] {
			t.Errorf("line %d lost an end", i)
		}
		for j := 1; j < len(line); j++ {
			if gap := line[j].Second - line[j-1].Second; gap <= 0 || gap > 30 {
				t.Errorf("line %d: %d s between two values", i, gap)
			}
		}
		for _, p := range line {
			peak = peak || p.HeartRate == 181
		}
		count += len(line)
	}
	if count > 400 || count < 380 || !peak {
		t.Errorf("%d values, with the highest: %v", count, peak)
	}
}

// Where a sensor fails all the time, the ends alone are too many.
func TestPulseCurve_ManyGaps(t *testing.T) {
	var points []model.PulsePoint
	for i := range 600 {
		points = append(points, pulseEvery(i*200, i*200+10+i%50, 5, 100)...)
	}
	points[3].HeartRate = 190
	got := pulseCurve(points, 400)
	count, peak, before := 0, false, -1
	for _, line := range got {
		if line[0].Second <= before {
			t.Fatal("lines are not in the order of time")
		}
		before = line[0].Second
		count += len(line)
		for _, p := range line {
			peak = peak || p.HeartRate == 190
		}
	}
	if count > 400 || count < 300 || !peak {
		t.Errorf("%d values, with the highest: %v", count, peak)
	}
}
