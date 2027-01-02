package geo

import (
	"math"
	"math/rand"
	"testing"

	"github.com/paulmach/orb"
)

func TestHausdorffDistance(t *testing.T) {
	t.Run("identical lines returns 0", func(t *testing.T) {
		ls := orb.LineString{
			{8.5417, 47.3769},
			{8.5617, 47.3869},
			{8.5817, 47.3769},
		}
		got := HausdorffDistance(ls, ls)
		if got != 0.0 {
			t.Errorf("HausdorffDistance(same, same) = %f, want 0", got)
		}
	})

	t.Run("parallel lines ~100m apart", func(t *testing.T) {
		// Two parallel east-west lines ~100m apart (1 degree lat ≈ 111320m)
		// 100m ≈ 0.0009 degrees
		ls1 := orb.LineString{
			{8.5000, 47.3000},
			{8.6000, 47.3000},
		}
		ls2 := orb.LineString{
			{8.5000, 47.3009}, // ~100m north
			{8.6000, 47.3009},
		}
		got := HausdorffDistance(ls1, ls2)
		gotM := got
		if gotM < 50 || gotM > 150 {
			t.Errorf("HausdorffDistance(parallel ~100m) = %.1f m, want ~100m", gotM)
		}
	})

	t.Run("asymmetric lines", func(t *testing.T) {
		// Line A has a point far from line B, so H(A,B) > H(B,A)
		ls1 := orb.LineString{
			{8.5000, 47.3000},
			{8.5000, 47.4000}, // ~11km north
		}
		ls2 := orb.LineString{
			{8.5000, 47.3000},
			{8.5000, 47.3100}, // short ~1km
		}
		got := HausdorffDistance(ls1, ls2)
		// H(ls1, ls2) = max(directed(ls1→ls2), directed(ls2→ls1))
		// directed(ls1→ls2): end of ls1 (47.4) is ~11km from nearest in ls2 (47.31) ≈ ~10km
		if got < 5000 {
			t.Errorf("HausdorffDistance asymmetric = %.1f m, want > 5000m", got)
		}
	})

	t.Run("empty input returns Inf", func(t *testing.T) {
		ls := orb.LineString{{8.5, 47.3}}
		got := HausdorffDistance(orb.LineString{}, ls)
		if !math.IsInf(got, 1) {
			t.Errorf("HausdorffDistance(empty, ls) = %f, want +Inf", got)
		}
		got2 := HausdorffDistance(ls, orb.LineString{})
		if !math.IsInf(got2, 1) {
			t.Errorf("HausdorffDistance(ls, empty) = %f, want +Inf", got2)
		}
	})
}

func TestFarthestPointPlanar(t *testing.T) {
	t.Run("identical lines returns 0", func(t *testing.T) {
		ls := orb.LineString{
			{0, 0},
			{100, 0},
			{100, 100},
		}
		got := FarthestPointPlanar(ls, ls)
		if got != 0.0 {
			t.Errorf("FarthestPointPlanar(same, same) = %f, want 0", got)
		}
	})

	t.Run("parallel lines 100 units apart", func(t *testing.T) {
		ls1 := orb.LineString{
			{0, 0},
			{1000, 0},
		}
		ls2 := orb.LineString{
			{0, 100},
			{1000, 100},
		}
		got := FarthestPointPlanar(ls1, ls2)
		if math.Abs(got-100) > 0.001 {
			t.Errorf("FarthestPointPlanar(parallel 100) = %f, want 100", got)
		}
	})

	t.Run("same path with different sampling returns 0", func(t *testing.T) {
		sparse := orb.LineString{
			{0, 0},
			{1000, 0},
		}
		dense := orb.LineString{
			{0, 0},
			{250, 0},
			{500, 0},
			{750, 0},
			{1000, 0},
		}
		got := FarthestPointPlanar(sparse, dense)
		if got != 0 {
			t.Errorf("FarthestPointPlanar(same path different sampling) = %f, want 0", got)
		}
	})

	t.Run("empty input returns Inf", func(t *testing.T) {
		ls := orb.LineString{{0, 0}}
		got := FarthestPointPlanar(orb.LineString{}, ls)
		if !math.IsInf(got, 1) {
			t.Errorf("FarthestPointPlanar(empty, ls) = %f, want +Inf", got)
		}
	})

	t.Run("the way between the points does not count", func(t *testing.T) {
		got := FarthestPointPlanar(orb.LineString{{0, 0}, {1000, 0}}, orb.LineString{{0, 0}, {500, 400}, {1000, 0}})
		if got != 0 {
			t.Errorf("got %f, want 0", got)
		}
	})
}

// HausdorffWithin gives the same answer as the distance, also right at it.
func TestHausdorffWithin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	line := func() (ls orb.LineString) {
		for range 1 + r.Intn(8) {
			ls = append(ls, orb.Point{2 + r.Float64()/100, 1 + r.Float64()/100})
		}
		return ls
	}
	within := 0
	for range 2000 {
		a, b := line(), line()
		distance := HausdorffDistance(a, b)
		for _, limit := range []float64{0, 100, 500, math.Nextafter(distance, 0), distance} {
			got := HausdorffWithin(a, b, limit)
			if got != (distance <= limit) {
				t.Fatalf("%v and %v: %g m, within %g m = %v", a, b, distance, limit, got)
			}
			if got && limit == 500 {
				within++
			}
		}
	}
	if within == 0 {
		t.Error("no lines are close to each other")
	}
	if HausdorffWithin(nil, line(), 1e9) || HausdorffWithin(line(), nil, 1e9) {
		t.Error("an empty line is close to another one")
	}
}
