package handler

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestComputeEffortMetricsPower(t *testing.T) {
	stream := make([]database.GPSStreamPoint, 7)
	for i := range stream {
		stream[i].Time = time.Unix(int64(i), 0)
	}
	stream[0].PowerW, stream[1].PowerW = new(200), new(100)
	stream[2].PowerW, stream[3].PowerW, stream[4].PowerW = new(0), new(0), new(0)
	for _, c := range []struct {
		name       string
		start, end int
		want       *float64
	}{
		{"effort with freewheeling", 0, 2, new(100.0)},
		{"freewheeling only", 2, 4, new(0.0)},
		{"dropouts do not count", 1, 6, new(25.0)},
		{"no power", 5, 6, nil},
	} {
		_, _, got, _ := computeEffortMetrics(stream, c.start, c.end)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: average power = %v, want %v", c.name, got, c.want)
		}
	}
}
