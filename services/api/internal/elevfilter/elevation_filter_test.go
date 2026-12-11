package elevfilter

import (
	"math"
	"testing"
)

// TestFilterElevationGainLossEmpty validates empty input
func TestFilterElevationGainLossEmpty(t *testing.T) {
	elevations := []float64{}
	distances := []float64{}
	gain, loss := FilterElevationGainLoss(elevations, distances, 5.0)
	if gain != 0 || loss != 0 {
		t.Errorf("Empty: expected 0, 0, got %.3f, %.3f", gain, loss)
	}
}

// TestFilterElevationGainLossSinglePoint validates single point
func TestFilterElevationGainLossSinglePoint(t *testing.T) {
	elevations := []float64{100.0}
	distances := []float64{0}
	gain, loss := FilterElevationGainLoss(elevations, distances, 5.0)
	if gain != 0 || loss != 0 {
		t.Errorf("Single point: expected 0, 0, got %.3f, %.3f", gain, loss)
	}
}

// TestFilterElevationGainLossFallbackDistances validates that nil distances
// triggers the fallback (5m per point estimation).
func TestFilterElevationGainLossFallbackDistances(t *testing.T) {
	// Monotonic climb: should produce gain > 0
	elevations := make([]float64, 50)
	for i := range 50 {
		elevations[i] = 100.0 + float64(i)
	}
	gain, loss := FilterElevationGainLoss(elevations, nil, 5.0)
	if gain < 10 {
		t.Errorf("Fallback distances: expected gain > 10, got %.3f", gain)
	}
	_ = loss
}

// TestFilterElevationGainLossClimb validates that a climb produces reasonable gain
func TestFilterElevationGainLossClimb(t *testing.T) {
	// Moderate climb with noise
	elevations := []float64{
		100.0, 101.5, 99.8, 102.2, 101.0,
		103.5, 102.3, 104.8, 103.2, 106.0,
		105.5, 107.2, 106.0, 108.5, 107.2,
		109.8, 108.5, 111.0, 110.0, 112.5,
		111.5, 113.8, 112.8, 115.0, 114.2,
	}
	distances := make([]float64, len(elevations))
	for i := range distances {
		distances[i] = float64(i) * 5.0
	}

	gain, _ := FilterElevationGainLoss(elevations, distances, 5.0)
	// Net climb ~14m (100 -> 114.2), with hysteresis some loss is filtered
	if gain < 5.0 {
		t.Errorf("Climb: expected gain > 5m, got %.3fm", gain)
	}
}

// BenchmarkFilterElevationGainLoss benchmarks full pipeline
func BenchmarkFilterElevationGainLoss(b *testing.B) {
	elevations := make([]float64, 3600)
	distances := make([]float64, 3600)
	for i := range 3600 {
		elevations[i] = 500.0 + float64(i%100)/10.0
		distances[i] = float64(i) * 5.0
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		FilterElevationGainLoss(elevations, distances, 5.0)
	}
}

func TestFilterElevationGainLossCumulativeMatchesTotal(t *testing.T) {
	n := 2000
	alts, dists := make([]float64, n), make([]float64, n)
	for i := range n {
		dists[i] = float64(i) * 1.3
		alts[i] = 500 + 120*math.Sin(float64(i)/180) + 0.8*math.Sin(float64(i)*1.7)
	}
	g, l := FilterElevationGainLoss(alts, dists, 1.3)
	cg, cl := FilterElevationGainLossCumulative(alts, dists, 1.3)
	if cg[n-1] != g || cl[n-1] != l {
		t.Fatalf("cumulative %v/%v, total %v/%v", cg[n-1], cl[n-1], g, l)
	}
	for i := 1; i < n; i++ {
		if cg[i] < cg[i-1] || cl[i] < cl[i-1] {
			t.Fatalf("running totals decrease at %d", i)
		}
	}
	if g0, l0 := FilterElevationGainLossCumulative([]float64{1}, nil, 0); len(g0) != 1 || g0[0] != 0 || l0[0] != 0 {
		t.Fatalf("one sample: %v %v", g0, l0)
	}
}
