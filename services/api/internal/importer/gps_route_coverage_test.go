package importer

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic reference point for all generated tracks.
const (
	testLat0 = 45.0
	testLng0 = 10.0
)

// metresToLatLng converts local metres around the synthetic reference point.
func metresToLatLng(x, y float64) LatLng {
	ky := orb.EarthRadius * math.Pi / 180
	kx := ky * math.Cos(testLat0*math.Pi/180)
	return LatLng{Lat: testLat0 + y/ky, Lng: testLng0 + x/kx}
}

// routeHeading is a gently winding heading (curve radius > 1.5 km, heading
// within ±1 rad), so the route never comes back near itself and a parallel
// route at 200 m offset never crosses it.
func routeHeading(s float64) float64 {
	return 0.6*math.Sin(s/3000) + 0.4*math.Sin(s/1100+1)
}

// routeCurve is the heading integrated along the arclength in 1 m steps.
type routeCurve struct {
	xs, ys []float64 // position at every metre
}

func newRouteCurve(lengthM int, heading func(s float64) float64) *routeCurve {
	c := &routeCurve{xs: make([]float64, lengthM+1), ys: make([]float64, lengthM+1)}
	for i := 1; i <= lengthM; i++ {
		th := heading(float64(i) - 0.5)
		c.xs[i] = c.xs[i-1] + math.Cos(th)
		c.ys[i] = c.ys[i-1] + math.Sin(th)
	}
	return c
}

// at returns position and unit normal at arclength s (linear interpolation).
func (c *routeCurve) at(s float64) (x, y, nx, ny float64) {
	i := int(s)
	if i >= len(c.xs)-1 {
		i = len(c.xs) - 2
	}
	f := s - float64(i)
	dx, dy := c.xs[i+1]-c.xs[i], c.ys[i+1]-c.ys[i]
	l := math.Hypot(dx, dy)
	return c.xs[i] + f*dx, c.ys[i] + f*dy, -dy / l, dx / l
}

// sampleTrack samples the curve from startM to endM every stepM metres, with
// uniform lateral noise of ±noiseM and a constant lateral offset.
func sampleTrack(c *routeCurve, startM, endM, stepM, offsetM, noiseM float64, rng *rand.Rand) []LatLng {
	return samplePositions(c, evenPositions(startM, endM, stepM, 0, 0), offsetM, noiseM, rng)
}

// evenPositions returns arclength positions every stepM metres. Every
// stopEveryM metres the recorder stays in place for stopSamples samples (a
// device without auto-pause during a stop); stopEveryM <= 0 disables stops.
func evenPositions(startM, endM, stepM, stopEveryM float64, stopSamples int) []float64 {
	var out []float64
	nextStop := startM + stopEveryM
	for s := startM; s <= endM; s += stepM {
		out = append(out, s)
		if stopEveryM > 0 && s >= nextStop {
			for range stopSamples {
				out = append(out, s)
			}
			nextStop += stopEveryM
		}
	}
	return out
}

func samplePositions(c *routeCurve, pos []float64, offsetM, noiseM float64, rng *rand.Rand) []LatLng {
	out := make([]LatLng, 0, len(pos))
	for _, s := range pos {
		x, y, nx, ny := c.at(s)
		d := offsetM
		if noiseM > 0 {
			d += (rng.Float64()*2 - 1) * noiseM
		}
		out = append(out, metresToLatLng(x+d*nx, y+d*ny))
	}
	return out
}

// dualDeviceLongPair simulates two devices recording the same 75 km trip at
// 2.5 m/s with ±5 m lateral noise. Device A samples every 1 s and keeps
// recording during ten 3-minute stops; device B samples every 1.3 s, pauses
// automatically while stopped, starts 20 m later and stops 30 m earlier. The
// stops shift which part of the route each index-subsampled point falls on.
func dualDeviceLongPair() (a, b []LatLng) {
	const length = 75000
	c := newRouteCurve(length, routeHeading)
	rng := rand.New(rand.NewPCG(1, 2))
	a = samplePositions(c, evenPositions(0, length, 2.5, 7000, 180), 0, 5, rng)
	b = sampleTrack(c, 20, length-30, 2.5*1.3, 0, 5, rng)
	return a, b
}

func TestGPSRouteCoverage_LongDualDeviceRecording(t *testing.T) {
	a, b := dualDeviceLongPair()
	if len(a) < 29000 || len(b) < 22000 {
		t.Fatalf("unexpected sample counts a=%d b=%d", len(a), len(b))
	}

	got := GPSRouteCoveragePercent(a, b, 50)
	if got < 95 {
		t.Errorf("GPSRouteCoveragePercent = %.1f%%, want >= 95%%", got)
	}
	// Symmetric inputs give the same result.
	if rev := GPSRouteCoveragePercent(b, a, 50); rev != got {
		t.Errorf("GPSRouteCoveragePercent not symmetric: %.2f vs %.2f", got, rev)
	}

	// Negative control: the point-to-point measure misses this pair because
	// 300 target points lie ~250 m apart on a 75 km track.
	old := GPSOverlapPercent(a, b, 50)
	if old >= 75 {
		t.Errorf("GPSOverlapPercent = %.1f%%, expected the density-dependent measure to stay below 75%%", old)
	}
	t.Logf("route coverage %.1f%%, point overlap %.1f%%", got, old)
}

func TestGPSRouteCoverage_ParallelRoute200m(t *testing.T) {
	const length = 30000
	c := newRouteCurve(length, routeHeading)
	rng := rand.New(rand.NewPCG(3, 4))
	a := sampleTrack(c, 0, length, 3, 0, 5, rng)
	b := sampleTrack(c, 0, length, 4, 200, 5, rng)

	if got := GPSRouteCoveragePercent(a, b, 50); got >= 10 {
		t.Errorf("parallel route 200 m apart: coverage %.1f%%, want < 10%%", got)
	}
}

func TestGPSRouteCoverage_HalfShared(t *testing.T) {
	const length = 40000
	const fork = length / 2
	c := newRouteCurve(length, routeHeading)
	// B follows A up to the fork, then turns away by 1.5 rad.
	cb := newRouteCurve(length, func(s float64) float64 {
		if s < fork {
			return routeHeading(s)
		}
		return routeHeading(s) + 1.5
	})
	rng := rand.New(rand.NewPCG(5, 6))
	a := sampleTrack(c, 0, length, 3, 0, 5, rng)
	b := sampleTrack(cb, 0, length, 4, 0, 5, rng)

	// Half of each track lies on the shared part. Beyond that only points
	// within 50 m of the fork count (~50 m / sin(1.5 rad) ≈ 0.1 % of the
	// track), and index subsampling shifts the share by < 1 point in 300.
	// ±3 % covers both with margin.
	got := GPSRouteCoveragePercent(a, b, 50)
	if got < 47 || got > 53 {
		t.Errorf("half-shared route: coverage %.1f%%, want 50 ± 3%%", got)
	}
}

func TestGPSRouteCoverage_GapDoesNotCoverCrossingRoute(t *testing.T) {
	// Route R runs north–south across y in [-40, 40] m at x = 0.
	var r []LatLng
	for y := -40.0; y <= 40; y += 1 {
		r = append(r, metresToLatLng(0, y))
	}
	// Track G runs west–east at y = 0 with a gap around x = 0, so the straight
	// line between the gap's endpoints would cross R.
	gapTrack := func(halfGap float64) []LatLng {
		var g []LatLng
		for x := -3000.0; x <= -halfGap; x += 5 {
			g = append(g, metresToLatLng(x, 0))
		}
		for x := halfGap; x <= 3000; x += 5 {
			g = append(g, metresToLatLng(x, 0))
		}
		return g
	}

	// 2 km gap: signal loss, R must not count as covered.
	if got := GPSRouteCoveragePercent(r, gapTrack(1000), 50); got != 0 {
		t.Errorf("2 km gap: coverage %.1f%%, want 0%%", got)
	}
	// Control: a 400 m step (sparse sampling) still counts as a travelled line.
	if got := GPSRouteCoveragePercent(r, gapTrack(200), 50); got != 100 {
		t.Errorf("400 m step: coverage %.1f%%, want 100%%", got)
	}
}

func TestGPSRouteCoverage_ShortTracks(t *testing.T) {
	const length = 1500
	c := newRouteCurve(length, routeHeading)
	rng := rand.New(rand.NewPCG(7, 8))
	a := sampleTrack(c, 0, length, 6, 0, 3, rng)   // 251 points
	b := sampleTrack(c, 3, length, 9.5, 0, 3, rng) // 158 points
	if len(a) >= 300 || len(b) >= 300 {
		t.Fatalf("tracks not short: a=%d b=%d", len(a), len(b))
	}

	got := GPSRouteCoveragePercent(a, b, 50)
	if got < 95 {
		t.Errorf("short tracks on the same route: coverage %.1f%%, want >= 95%%", got)
	}
	for range 3 {
		if again := GPSRouteCoveragePercent(a, b, 50); again != got {
			t.Fatalf("result not stable: %.2f vs %.2f", got, again)
		}
	}

	if got := GPSRouteCoveragePercent(a[:1], b, 50); got != 0 {
		t.Errorf("single-point track: %.1f%%, want 0", got)
	}
	if got := GPSRouteCoveragePercent(a[:2], b[:2], 50); got != 100 {
		t.Errorf("two-point tracks on the same spot: %.1f%%, want 100", got)
	}
	// radius <= 0 falls back to 50 m.
	if got0 := GPSRouteCoveragePercent(a, b, 0); got0 != got {
		t.Errorf("radius 0 fallback: %.1f%%, want %.1f%%", got0, got)
	}
}

func TestGPSRouteCoverage_AntimeridianCrossing(t *testing.T) {
	var a, b []LatLng
	for i := range 400 {
		lng := 179.98 + float64(i)*0.0001 // crosses 180°
		if lng > 180 {
			lng -= 360
		}
		a = append(a, LatLng{Lat: -16.5, Lng: lng})
		b = append(b, LatLng{Lat: -16.5 + 0.00002, Lng: lng})
	}
	if got := GPSRouteCoveragePercent(a, b, 50); got != 100 {
		t.Errorf("antimeridian crossing: coverage %.1f%%, want 100%%", got)
	}
}

// TestGPSRouteCoverage_NotForIdentityCheck documents why the import identity
// check keeps GPSOverlapPercent: a second device running 8 m beside the first
// covers the route even at 10 m, but must not be taken as the same recording.
func TestGPSRouteCoverage_NotForIdentityCheck(t *testing.T) {
	const length = 20000
	c := newRouteCurve(length, routeHeading)
	a := samplePositions(c, evenPositions(0, length, 2.5, 3000, 120), 0, 0, nil)
	b := sampleTrack(c, 1, length, 3.25, 8, 0, nil)

	if got := GPSOverlapPercent(a, b, 10); got >= 98 {
		t.Errorf("GPSOverlapPercent(10 m) = %.1f%%, second device must stay below the 98%% identity threshold", got)
	}
	if got := GPSRouteCoveragePercent(a, b, 10); got < 98 {
		t.Errorf("GPSRouteCoveragePercent(10 m) = %.1f%%, expected >= 98%% (documents why it is not used for identity)", got)
	}
}

func TestGPSRouteCoverage_DropsInvalidPoints(t *testing.T) {
	const length = 5000
	c := newRouteCurve(length, routeHeading)
	rng := rand.New(rand.NewPCG(9, 10))
	a := sampleTrack(c, 0, length, 5, 0, 3, rng)
	b := sampleTrack(c, 2, length, 7, 0, 3, rng)
	want := GPSRouteCoveragePercent(a, b, 50)

	bad := []LatLng{
		{Lat: math.NaN(), Lng: testLng0},
		{Lat: testLat0, Lng: math.Inf(1)},
		{Lat: 91, Lng: testLng0},
		{Lat: testLat0, Lng: -180.5},
	}
	dirtyA := append(append(slices.Clone(bad[:2]), a...), bad[2:]...)
	dirtyB := slices.Insert(slices.Clone(b), len(b)/2, bad...)
	got := GPSRouteCoveragePercent(dirtyA, dirtyB, 50)
	if math.IsNaN(got) || got < want-1 {
		t.Errorf("with invalid points: %.1f%%, want about %.1f%%", got, want)
	}
	if got := GPSRouteCoveragePercent(bad, bad, 50); got != 0 {
		t.Errorf("only invalid points: %.1f%%, want 0", got)
	}
}

// A stray (0, 0) fix must not move the projection's reference latitude: at
// 60° N a reference latitude of 30° would stretch east-west distances by 73 %
// and push a second device 35 m east of the first out of the 50 m radius.
func TestGPSRouteCoverage_OutlierDoesNotShiftProjection(t *testing.T) {
	ky := orb.EarthRadius * math.Pi / 180
	kx := ky * math.Cos(60*math.Pi/180)
	var a, b []LatLng
	for i := range 2000 {
		y := float64(i) * 3 // north-south route, 6 km
		a = append(a, LatLng{Lat: 60 + y/ky, Lng: 10})
		b = append(b, LatLng{Lat: 60 + y/ky, Lng: 10 + 35/kx})
	}
	want := GPSRouteCoveragePercent(a, b, 50)
	if want < 99 {
		t.Fatalf("baseline: %.1f%%, want >= 99%%", want)
	}
	a = slices.Insert(a, 1000, LatLng{Lat: 0, Lng: 0})
	if got := GPSRouteCoveragePercent(a, b, 50); got < 99 {
		t.Errorf("with a (0, 0) outlier: %.1f%%, want >= 99%%", got)
	}
}

// The grid lookup must agree exactly with a naive scan over all segments
// (same gap rule), including long diagonal segments spanning many cells,
// gaps, and points on cell boundaries.
func TestSegmentGrid_MatchesNaiveScan(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	naive := func(track []orb.Point, p orb.Point, r float64) bool {
		rSq := r * r
		maxSq := routeCoverageMaxSegmentM * routeCoverageMaxSegmentM
		for i, a := range track {
			if pointSegmentDistSq(p, a, a) <= rSq {
				return true
			}
			if i+1 < len(track) {
				b := track[i+1]
				dx, dy := b[0]-a[0], b[1]-a[1]
				if dx*dx+dy*dy <= maxSq && pointSegmentDistSq(p, a, b) <= rSq {
					return true
				}
			}
		}
		return false
	}
	for _, r := range []float64{10, 37.5, 50} {
		cell := max(r, routeCoverageMinCellM)
		for trial := range 20 {
			// Random walk: mostly short steps, some long diagonal ones up to
			// 480 m, some gaps beyond 500 m, some vertices snapped to cell
			// boundaries.
			track := []orb.Point{{0, 0}}
			for range 400 {
				last := track[len(track)-1]
				var step float64
				switch k := rng.IntN(20); {
				case k == 0:
					step = 600 + rng.Float64()*1500
				case k < 4:
					step = 200 + rng.Float64()*280
				default:
					step = rng.Float64() * 40
				}
				ang := rng.Float64() * 2 * math.Pi
				q := orb.Point{last[0] + step*math.Cos(ang), last[1] + step*math.Sin(ang)}
				if rng.IntN(5) == 0 {
					q = orb.Point{math.Round(q[0]/cell) * cell, math.Round(q[1]/cell) * cell}
				}
				track = append(track, q)
			}
			g := newSegmentGrid(track, cell)
			minX, maxX, minY, maxY := 0.0, 0.0, 0.0, 0.0
			for _, p := range track {
				minX, maxX = min(minX, p[0]), max(maxX, p[0])
				minY, maxY = min(minY, p[1]), max(maxY, p[1])
			}
			mismatches := 0
			for q := range 3000 {
				p := orb.Point{
					minX - 100 + rng.Float64()*(maxX-minX+200),
					minY - 100 + rng.Float64()*(maxY-minY+200),
				}
				switch q % 3 {
				case 1: // on a vertical cell boundary
					p[0] = math.Round(p[0]/cell) * cell
				case 2: // near a track vertex, at about the radius
					v := track[rng.IntN(len(track))]
					ang := rng.Float64() * 2 * math.Pi
					d := r * (0.9 + rng.Float64()*0.2)
					p = orb.Point{v[0] + d*math.Cos(ang), v[1] + d*math.Sin(ang)}
				}
				if g.within(p, r) != naive(track, p, r) {
					mismatches++
				}
			}
			if mismatches != 0 {
				t.Errorf("radius %.1f trial %d: %d mismatches between grid and naive scan", r, trial, mismatches)
			}
		}
	}
}

// shortInLongPairs returns two full recordings X and Y of an 80 km route and a
// recording Z of a 10 km stretch of it, as fusion candidate pairs the way
// CheckTier2 stores them (mutual coverage), plus the one-sided coverage of
// the partial pair.
func shortInLongPairs(t *testing.T) (pairs []model.PairData, zInX, xInZ float64) {
	t.Helper()
	const length = 80000
	c := newRouteCurve(length, routeHeading)
	rng := rand.New(rand.NewPCG(13, 14))
	x := sampleTrack(c, 0, length, 5, 0, 5, rng)
	y := sampleTrack(c, 10, length-10, 6.5, 0, 5, rng)
	z := sampleTrack(c, 30000, 40000, 4, 0, 5, rng)

	pair := func(idA, idB string, a, b []LatLng) model.PairData {
		aInB, bInA := GPSRouteCoverage(a, b, 50)
		if math.Max(aInB, bInA) < 75 {
			t.Fatalf("%s-%s is not a candidate: %.1f / %.1f", idA, idB, aInB, bInA)
		}
		return model.PairData{ActivityIDA: idA, ActivityIDB: idB, OverlapPercent: math.Min(aInB, bInA)}
	}
	zInX, xInZ = GPSRouteCoverage(z, x, 50)
	return []model.PairData{pair("x", "y", x, y), pair("x", "z", x, z), pair("y", "z", y, z)}, zInX, xInZ
}

func TestGPSRouteCoverage_ShortInsideLongIsCandidateButNotMutual(t *testing.T) {
	pairs, zInX, xInZ := shortInLongPairs(t)
	if zInX < 95 {
		t.Errorf("short track inside long: one-sided coverage %.1f%%, want >= 95%%", zInX)
	}
	// 10 of 80 km of the long track lie on the short one.
	if xInZ < 8 || xInZ > 18 {
		t.Errorf("long track covered by short: %.1f%%, want about 12.5%%", xInZ)
	}
	for _, p := range pairs {
		full := p.ActivityIDB == "y"
		if full && p.OverlapPercent < 75 {
			t.Errorf("full dual recording %s-%s: mutual %.1f%%, want >= 75%%", p.ActivityIDA, p.ActivityIDB, p.OverlapPercent)
		}
		if !full && p.OverlapPercent >= 75 {
			t.Errorf("partial recording %s-%s: mutual %.1f%%, want < 75%%", p.ActivityIDA, p.ActivityIDB, p.OverlapPercent)
		}
	}
}

func TestGPSRouteCoverage_ShortInsideLongIsNotGrouped(t *testing.T) {
	pairs, _, _ := shortInLongPairs(t)

	// The full dual recording forms a clique; the partial one does not join it.
	cliques := fusion.BuildCliques(pairs, 75)
	if len(cliques) != 1 {
		t.Fatalf("cliques = %v, want exactly one", cliques)
	}
	got := slices.Sorted(slices.Values(cliques[0]))
	if !slices.Equal(got, []string{"x", "y"}) {
		t.Errorf("clique = %v, want [x y]", got)
	}

	// Without the full pair, the partial pair alone does not start a clique.
	if cl := fusion.BuildCliques(pairs[1:2], 75); len(cl) != 0 {
		t.Errorf("partial pair alone: cliques = %v, want none", cl)
	}
}

func BenchmarkGPSOverlapPercentLong(b *testing.B) {
	ta, tb := dualDeviceLongPair()
	b.ResetTimer()
	for range b.N {
		GPSOverlapPercent(ta, tb, 50)
	}
}

func BenchmarkGPSRouteCoveragePercentLong(b *testing.B) {
	ta, tb := dualDeviceLongPair()
	b.ResetTimer()
	for range b.N {
		GPSRouteCoveragePercent(ta, tb, 50)
	}
}

func BenchmarkGPSRouteCoveragePercentLongRadius10(b *testing.B) {
	ta, tb := dualDeviceLongPair()
	b.ResetTimer()
	for range b.N {
		GPSRouteCoveragePercent(ta, tb, 10)
	}
}

func TestRouteCoverageDoesNotBridgeLegs(t *testing.T) {
	// The missing stretch is shorter than the ordinary dropout threshold.
	route := gpsRoute{
		points: []LatLng{metresToLatLng(-200, 0), metresToLatLng(-100, 0), metresToLatLng(100, 0), metresToLatLng(200, 0)},
		breaks: []int{2},
	}
	crossing := gpsRoute{points: []LatLng{metresToLatLng(0, -10), metresToLatLng(0, 10)}}
	if a, b := routeCoverage(route, crossing, 50); a != 0 || b != 0 {
		t.Errorf("coverage through the gap = %v/%v, want 0/0", a, b)
	}
	if a, b := routeCoverage(crossing, route, 50); a != 0 || b != 0 {
		t.Errorf("reverse coverage through the gap = %v/%v, want 0/0", a, b)
	}
}
