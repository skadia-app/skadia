package geo

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"

	"github.com/paulmach/orb"
)

// coveredByAllLegs is LineCoveredPlanar without an index: it looks at every leg
// of other for every point and edge of line. Both must always agree.
func coveredByAllLegs(line, other orb.LineString, limit float64) bool {
	if len(line) == 0 || len(other) == 0 {
		return false
	}
	distances := make([]float64, len(line))
	for i, p := range line {
		if distances[i] = pointToLineStringDistancePlanar(p, other); distances[i] > limit {
			return false
		}
	}
	for i := 1; i < len(line); i++ {
		if (distances[i-1]+distances[i]+pointDistancePlanar(line[i-1], line[i]))/2 <= limit {
			continue
		}
		if !edgeCoveredByAllLegs(line[i-1], line[i], other, limit) {
			return false
		}
	}
	return true
}

func edgeCoveredByAllLegs(p, q orb.Point, other orb.LineString, limit float64) bool {
	const rounding = 1e-9
	reach := orb.Bound{Min: p, Max: p}.Extend(q).Pad(limit)
	var near []span
	for i := range max(1, len(other)-1) {
		a, b := other[i], other[min(i+1, len(other)-1)]
		if max(a[0], b[0]) < reach.Min[0] || min(a[0], b[0]) > reach.Max[0] ||
			max(a[1], b[1]) < reach.Min[1] || min(a[1], b[1]) > reach.Max[1] {
			continue
		}
		if s, ok := spanNearSegment(p, q, a, b, limit); ok {
			near = append(near, s)
		}
	}
	slices.SortFunc(near, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	covered := 0.0
	for _, s := range near {
		if s.from > covered+rounding {
			return false
		}
		covered = max(covered, s.to)
	}
	return covered >= 1-rounding
}

// linePairs returns a course of n points and lines that run near it, by name.
func linePairs(n int, random *rand.Rand) map[string][2]orb.LineString {
	line := func(points int, at func(i float64) (x, y float64)) orb.LineString {
		out := make(orb.LineString, points)
		for i := range out {
			x, y := at(float64(i))
			// Coordinates as large as in Central Europe.
			out[i] = orb.Point{950_000 + x, 5_900_000 + y}
		}
		return out
	}
	winding := func(i float64) (x, y float64) { return i * 5, 700 * math.Sin(i/140) }
	moved := func(course orb.LineString, move func(i int) (x, y float64)) orb.LineString {
		out := slices.Clone(course)
		for i := range out {
			x, y := move(i)
			out[i] = orb.Point{out[i][0] + x, out[i][1] + y}
		}
		return out
	}
	noise := func(size float64) func(int) (x, y float64) {
		return func(int) (x, y float64) { return size * (random.Float64() - 0.5), size * (random.Float64() - 0.5) }
	}
	course := line(n, winding)
	lap := max(4, n/2)
	laps := line(n, func(i float64) (x, y float64) {
		angle := 2 * math.Pi * i / float64(lap)
		return float64(lap) * math.Sin(angle), float64(lap) * math.Cos(angle)
	})
	hairpins := line(n, func(i float64) (x, y float64) { return i * 3, 200 * float64(int(i)%2) })
	straight := line(n, func(i float64) (x, y float64) { return i * 5, 0 })
	longLegs := line(n, func(i float64) (x, y float64) {
		if int(i)%50 == 0 {
			return i * 5, 20_000
		}
		return i * 5, 0
	})
	return map[string][2]orb.LineString{
		"parallel":    {course, moved(course, func(int) (x, y float64) { return 0, 20 })},
		"noisy":       {course, moved(course, noise(8))},
		"very noisy":  {course, moved(course, noise(70))},
		"at limit":    {straight, moved(straight, func(int) (x, y float64) { return 0, 29.999 })},
		"detour":      {course, moved(course, func(i int) (x, y float64) { return 0, 28 * max(0, 1-math.Abs(float64(i-n/2))/10) })},
		"loop twice":  {laps, moved(laps, noise(8))},
		"hairpins":    {hairpins, moved(hairpins, noise(8))},
		"long legs":   {longLegs, moved(longLegs, noise(8))},
		"one leg":     {straight, orb.LineString{straight[0], straight[len(straight)-1]}},
		"other place": {course, moved(course, func(int) (x, y float64) { return 0, 5000 })},
	}
}

// requireSameAnswer compares both ways to decide, and returns the answer.
func requireSameAnswer(t *testing.T, line, other orb.LineString, limit float64) bool {
	t.Helper()
	want := coveredByAllLegs(line, other, limit)
	if got := LineCoveredPlanar(line, other, limit); got != want {
		t.Fatalf("limit %v: got %v, want %v\nline %v\nother %v", limit, got, want, line, other)
	}
	return want
}

// requireSameDistances compares the distance of every point of line from other
// bit by bit.
func requireSameDistances(t *testing.T, line, other orb.LineString) {
	t.Helper()
	index, near := newLineIndex(other), 0
	for _, p := range line {
		var got float64
		got, near = index.distance(p, near)
		if want := pointToLineStringDistancePlanar(p, other); math.Float64bits(got) != math.Float64bits(want) {
			t.Fatalf("distance of %v is %v, want %v\nother %v", p, got, want, other)
		}
	}
}

// requireSameAnswers compares both ways at the given limits and around the
// smallest limit that covers the line, and the distances behind them.
func requireSameAnswers(t *testing.T, line, other orb.LineString, limits ...float64) (covered, missed int) {
	t.Helper()
	count := func(answer bool) {
		if answer {
			covered++
		} else {
			missed++
		}
	}
	for _, limit := range limits {
		count(requireSameAnswer(t, line, other, limit))
	}
	if len(line) == 0 || len(other) == 0 {
		return covered, missed
	}
	requireSameDistances(t, line, other)
	// The smallest limit, found among all numbers from 0 to infinity. The
	// farthest point decides it, or a place between two points.
	smallest := math.Float64frombits(uint64(sort.Search(int(math.Float64bits(math.Inf(1))), func(bits int) bool {
		return coveredByAllLegs(line, other, math.Float64frombits(uint64(bits)))
	})))
	for _, edge := range []float64{FarthestPointPlanar(line, other), smallest} {
		for _, limit := range []float64{math.Nextafter(edge, 0), edge, math.Nextafter(edge, math.Inf(1)), edge * (1 - 1e-12), edge * (1 + 1e-12)} {
			count(requireSameAnswer(t, line, other, limit))
		}
	}
	return covered, missed
}

func TestLineCoveredPlanarAgreesWithAllLegs(t *testing.T) {
	covered, missed := 0, 0
	compare := func(t *testing.T, a, b orb.LineString, limits ...float64) {
		t.Helper()
		for _, pair := range [][2]orb.LineString{{a, b}, {b, a}} {
			c, m := requireSameAnswers(t, pair[0], pair[1], limits...)
			covered, missed = covered+c, missed+m
		}
	}

	t.Run("courses", func(t *testing.T) {
		random := rand.New(rand.NewPCG(5, 6))
		for _, n := range []int{2, 3, 8, 9, 10, 17, 65, 66, 100} {
			for _, pair := range linePairs(n, random) {
				compare(t, pair[0], pair[1], 0, 10, 30, 35)
			}
		}
	})

	t.Run("random", func(t *testing.T) {
		random := rand.New(rand.NewPCG(7, 8))
		for range 250 {
			// Few different coordinates give repeated points, legs without
			// length, legs on top of each other and equal distances.
			scale := []float64{1, 1e-3, 1e6}[random.IntN(3)]
			origin := []float64{0, 5_900_000, -1e12}[random.IntN(3)]
			steps := 2 + random.IntN(60)
			place := func() float64 { return origin + scale*float64(random.IntN(steps)) }
			walk := func(points int) orb.LineString {
				out := orb.LineString{{place(), place()}}
				for len(out) < points {
					last := out[len(out)-1]
					switch random.IntN(8) {
					case 0:
						out = append(out, last)
					case 1:
						out = append(out, orb.Point{place(), place()})
					default:
						out = append(out, orb.Point{last[0] + scale*(random.Float64()*4-2), last[1] + scale*(random.Float64()*4-2)})
					}
				}
				return out
			}
			line := walk(1 + random.IntN(40))
			other := walk(1 + random.IntN(80))
			if random.IntN(2) == 0 { // near the line, with other points
				other = nil
				for _, p := range line {
					for range random.IntN(4) {
						other = append(other, orb.Point{p[0] + scale*random.Float64(), p[1] + scale*random.Float64()})
					}
				}
			}
			compare(t, line, other, scale*random.Float64()*5)
		}
	})

	t.Run("extreme", func(t *testing.T) {
		random := rand.New(rand.NewPCG(9, 10))
		values := []float64{0, math.Copysign(0, -1), 1, -1, 1e-320, -1e-320, 1e-170, 1e-160, 1e16, -1e16, 1e150, 1e155, -1e155,
			1e200, -1e200, math.MaxFloat64, -math.MaxFloat64, math.Inf(1), math.Inf(-1), math.NaN(), 2e7, 2e7 + 1e-8}
		some := func() float64 { return values[random.IntN(len(values))] }
		for range 2000 {
			lines := [2]orb.LineString{}
			for i := range lines {
				for range 1 + random.IntN(30) {
					lines[i] = append(lines[i], orb.Point{some(), some()})
				}
			}
			compare(t, lines[0], lines[1], some(), 30, math.NaN())
		}
	})

	point := orb.LineString{{5, 5}}
	still := orb.LineString{{5, 5}, {5, 5}, {5, 5}}
	compare(t, nil, nil, 30)
	compare(t, nil, point, 30)
	compare(t, point, point, 0, 30, -1)
	compare(t, point, still, 0, 30, -1)
	compare(t, still, orb.LineString{{5, 35}}, 29, 30, 31)
	compare(t, still, orb.LineString{{0, 35}, {9, 35}}, 29, 30, 31)

	if covered < 1000 || missed < 1000 {
		t.Fatalf("one-sided samples: %d covered, %d missed", covered, missed)
	}
}

// The distance decides whether the exact calculation runs at all, so it must be
// the same to the last bit.
func TestLineIndexDistanceIsExact(t *testing.T) {
	random := rand.New(rand.NewPCG(11, 12))
	for _, n := range []int{2, 9, 10, 100, 1000} {
		for _, pair := range linePairs(n, random) {
			requireSameDistances(t, pair[0], pair[1])
		}
	}
}

func TestFarthestPointPlanarLooksAtEveryLeg(t *testing.T) {
	random := rand.New(rand.NewPCG(17, 18))
	for _, n := range []int{2, 10, 100, 1000} {
		for name, pair := range linePairs(n, random) {
			want := 0.0
			for _, p := range pair[0] {
				want = max(want, pointToLineStringDistancePlanar(p, pair[1]))
			}
			if got := FarthestPointPlanar(pair[0], pair[1]); got != want {
				t.Errorf("%s, %d points: got %v, want %v", name, n, got, want)
			}
		}
	}
	if got := FarthestPointPlanar(orb.LineString{{0, 0}}, nil); !math.IsInf(got, 1) {
		t.Errorf("distance from an empty line is %v", got)
	}
}

// The calculated end of a leg can lie beyond its last point. Here it is closer
// than the next leg, which starts at the same point in another leaf.
func TestLineIndexAllowsForRounding(t *testing.T) {
	random := rand.New(rand.NewPCG(13, 14))
	closer := 0
	for range 200 {
		end := random.Float64()
		line := make(orb.LineString, legsPerLeaf+2)
		for i := range line {
			line[i] = orb.Point{-1000 * random.Float64(), 0}
		}
		line[legsPerLeaf] = orb.Point{end, 0}
		p := orb.Point{end + 1, 0}
		want := pointToLineStringDistancePlanar(p, line)
		if got, _ := newLineIndex(line).distance(p, 1); got != want {
			t.Fatalf("distance %v, want %v\nline %v", got, want, line)
		}
		if want < pointDistancePlanar(p, line[legsPerLeaf]) {
			closer++
		}
	}
	if closer == 0 {
		t.Fatal("no leg ends beyond its last point")
	}
}

func TestLineIndexFindsTheLegsInAnArea(t *testing.T) {
	random := rand.New(rand.NewPCG(15, 16))
	for range 2000 {
		// On a small grid many legs only touch the area.
		place := func() orb.Point { return orb.Point{float64(random.IntN(12)), float64(random.IntN(12))} }
		line := make(orb.LineString, 1+random.IntN(40))
		for i := range line {
			line[i] = place()
		}
		area := orb.Bound{Min: place()}
		area.Max = orb.Point{area.Min[0] + float64(random.IntN(4)), area.Min[1] + float64(random.IntN(4))}
		var got, want []orb.LineString
		touching := func(points orb.LineString) (legs []orb.LineString) {
			for i := range max(1, len(points)-1) {
				leg := orb.LineString{points[i], points[min(i+1, len(points)-1)]}
				if leg.Bound().Intersects(area) {
					legs = append(legs, leg)
				}
			}
			return legs
		}
		newLineIndex(line).eachLeaf(1, &area, func(points orb.LineString) { got = append(got, touching(points)...) })
		want = touching(line)
		if !slices.EqualFunc(got, want, orb.LineString.Equal) {
			t.Fatalf("got %v, want %v\nline %v\narea %v", got, want, line, area)
		}
	}
}

func BenchmarkLineCoveredPlanar(b *testing.B) {
	for _, n := range []int{20, 1000, 6000, 30_000, 100_000} {
		pairs := linePairs(n, rand.New(rand.NewPCG(1, 2)))
		for _, name := range []string{"parallel", "noisy", "at limit", "detour", "loop twice", "hairpins", "long legs", "one leg"} {
			b.Run(fmt.Sprintf("%s/%d", name, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					LineCoveredPlanar(pairs[name][0], pairs[name][1], 30)
					LineCoveredPlanar(pairs[name][1], pairs[name][0], 30)
				}
			})
		}
	}
}

// A ride is compared with a course in both directions.
func BenchmarkRideAlongCourse(b *testing.B) {
	pair := linePairs(3000, rand.New(rand.NewPCG(1, 2)))["noisy"]
	for _, points := range []int{20, 200, 2000} {
		var course orb.LineString
		for i := range points {
			course = append(course, pair[0][i*(len(pair[0])-1)/(points-1)])
		}
		b.Run(fmt.Sprint(points), func(b *testing.B) {
			for b.Loop() {
				FarthestPointPlanar(pair[1], course)
				LineCoveredPlanar(course, pair[1], 2000)
			}
		})
	}
}
