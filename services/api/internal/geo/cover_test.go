package geo

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/paulmach/orb"
)

func TestLineCoveredPlanar(t *testing.T) {
	edge := orb.LineString{{0, 0}, {1000, 0}}
	for _, tc := range []struct {
		name        string
		line, other orb.LineString
		want        bool
	}{
		{"same line, other sampling", edge, orb.LineString{{0, 0}, {300, 0}, {700, 0}, {1000, 0}}, true},
		{"at the limit", edge, orb.LineString{{0, 30}, {1000, 30}}, true},
		{"beyond the limit", edge, orb.LineString{{0, 31}, {1000, 31}}, false},
		{"detour between the vertices", edge, orb.LineString{{0, 0}, {500, 40}, {1000, 0}}, false},
		{"small detour", edge, orb.LineString{{0, 0}, {500, 20}, {1000, 0}}, true},
		{"edge left out", orb.LineString{{0, 0}, {100, 200}, {400, 0}, {0, 0}}, orb.LineString{{0, 0}, {100, 200}, {400, 0}, {100, 200}, {0, 0}}, false},
		{"covered by parts in another order", edge, orb.LineString{{500, 0}, {1000, 0}, {1000, 20}, {0, 20}}, true},
		{"single point close", orb.LineString{{0, 0}, {40, 0}}, orb.LineString{{20, 0}}, true},
		{"single point far from the middle", orb.LineString{{0, 0}, {100, 0}}, orb.LineString{{0, 0}}, false},
		{"repeated vertices", orb.LineString{{0, 0}, {0, 0}, {1000, 0}}, orb.LineString{{0, 0}, {0, 0}, {1000, 0}, {1000, 0}}, true},
		{"empty", nil, edge, false},
		{"other empty", edge, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LineCoveredPlanar(tc.line, tc.other, 30); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A ride along the line counts however it is recorded: in either direction,
// with few points and with the points beside the line.
func TestLineCoveredPlanarAcceptsRidesAlongTheLine(t *testing.T) {
	const limit = 30.0
	random := rand.New(rand.NewPCG(3, 4))
	for range 2000 {
		// Coordinates as large as in Central Europe.
		line := orb.LineString{{950_000, 5_900_000}}
		for range 6 {
			last := line[len(line)-1]
			line = append(line, orb.Point{last[0] + random.Float64()*800 - 200, last[1] + random.Float64()*800 - 400})
		}
		offset := orb.Point{random.Float64()*40 - 20, random.Float64()*40 - 20}
		var ride orb.LineString
		for i := 1; i < len(line); i++ {
			steps := 1 + random.IntN(40)
			for step := range steps {
				share := float64(step) / float64(steps)
				ride = append(ride, orb.Point{
					line[i-1][0] + share*(line[i][0]-line[i-1][0]) + offset[0],
					line[i-1][1] + share*(line[i][1]-line[i-1][1]) + offset[1],
				})
			}
		}
		ride = append(ride, orb.Point{line[len(line)-1][0] + offset[0], line[len(line)-1][1] + offset[1]})
		if random.IntN(2) == 0 {
			slices.Reverse(ride)
		}
		if !LineCoveredPlanar(line, ride, limit) {
			t.Fatalf("not covered\nline %v\nride %v", line, ride)
		}
	}
}

// A long line at a constant distance near the limit needs the exact
// calculation for every edge.
func BenchmarkLineCoveredPlanar(b *testing.B) {
	var line, ride orb.LineString
	for i := range 2000 {
		line = append(line, orb.Point{float64(i) * 5, 0})
		ride = append(ride, orb.Point{float64(i) * 5, 29})
	}
	b.Run("points", func(b *testing.B) {
		for b.Loop() {
			FarthestPointPlanar(line, ride)
		}
	})
	b.Run("whole line", func(b *testing.B) {
		for b.Loop() {
			LineCoveredPlanar(line, ride, 30)
		}
	})
}

// Measuring at many points along the line must give the same answer.
func TestLineCoveredPlanarAgreesWithSampling(t *testing.T) {
	const limit, margin = 30.0, 0.2
	random := rand.New(rand.NewPCG(1, 2))
	answers := map[bool]int{}
	for range 3000 {
		line, other := orb.LineString{{0, 0}}, orb.LineString{{0, 0}}
		for i := 1; i <= 4; i++ {
			next := orb.Point{float64(i) * 120, random.Float64() * 60}
			line = append(line, next)
			other = append(other,
				orb.Point{next[0] - 60 + random.Float64()*20, random.Float64() * 60},
				orb.Point{next[0] + random.Float64()*20 - 10, next[1] + random.Float64()*30 - 15})
		}
		farthest := 0.0
		for i := 1; i < len(line); i++ {
			for step := range 2001 {
				share := float64(step) / 2000
				p := orb.Point{line[i-1][0] + share*(line[i][0]-line[i-1][0]), line[i-1][1] + share*(line[i][1]-line[i-1][1])}
				farthest = max(farthest, pointToLineStringDistancePlanar(p, other))
			}
		}
		if farthest > limit-margin && farthest < limit+margin {
			continue // too close to the limit for the samples
		}
		got := LineCoveredPlanar(line, other, limit)
		if got != (farthest <= limit) {
			t.Fatalf("got %v, farthest sample %.2f\nline %v\nother %v", got, farthest, line, other)
		}
		answers[got]++
	}
	if answers[true] < 100 || answers[false] < 100 {
		t.Fatalf("one-sided samples: %v", answers)
	}
}
