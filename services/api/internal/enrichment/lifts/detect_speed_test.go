package lifts

import (
	"math"
	"testing"
	"time"
)

// gentleTour is an hour of steady movement over a hill, one sample per second,
// without a lift. Its track is straight enough that nearly every sample opens
// a candidate that grows for a long time before it is rejected.
func gentleTour(n int) []StreamPoint {
	const metersPerDegree = 111320.0
	start := time.Date(2030, 6, 1, 8, 0, 0, 0, time.UTC)
	rows := make([]StreamPoint, 0, n+1)
	total, prevE, prevN := 0.0, 0.0, 0.0
	for s := 0; s <= n; s++ {
		north := 1.3 * float64(s)
		east := 40 * math.Sin(north/300)
		total += math.Hypot(east-prevE, north-prevN)
		prevE, prevN = east, north
		rows = append(rows, StreamPoint{
			Time:      start.Add(time.Duration(s) * time.Second),
			Lat:       new(10 + north/metersPerDegree),
			Lng:       new(20 + east/(metersPerDegree*math.Cos(10*math.Pi/180))),
			AltitudeM: new(800 + 150*(1-math.Cos(2*math.Pi*float64(s)/float64(n)))),
			SpeedMs:   new(1.3),
			DistanceM: new(total),
		})
	}
	return rows
}

func BenchmarkDetectGentleTour(b *testing.B) {
	rows := gentleTour(3600)
	cfg := DefaultDetectorConfig("hiking")
	for b.Loop() {
		DetectHeuristicWithIndices(rows, cfg)
	}
}
