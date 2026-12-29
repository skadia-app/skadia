package handler

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestTimingTraversalPairing(t *testing.T) {
	ep := &database.SegmentEndpoints{StartLng: 1, EndLng: 1.002, LengthM: 2000}
	for _, tc := range []struct {
		name   string
		points map[int]float64
		want   []traversal
	}{
		{"nearest, first tie, five index gap", map[int]float64{0: 1.0002, 5: 1, 6: 1, 9: 1.002, 10: 1.0021, 16: 1}, []traversal{{5, 9, false}, {9, 16, true}}},
		{"two starts share first finish regardless of length", map[int]float64{0: 1, 6: 1, 10: 1.002, 16: 1.002}, []traversal{{0, 10, false}, {6, 10, false}}},
		{"skip early exit", map[int]float64{0: 1, 2: 1.002, 8: 1.002, 11: 1}, []traversal{{0, 8, false}, {2, 11, true}, {8, 11, true}}},
		{"one end", map[int]float64{0: 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := make([]database.GPSStreamPoint, 17)
			for i, x := range tc.points {
				stream[i].Lng = x
			}
			if got := findTraversals(stream, ep); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
