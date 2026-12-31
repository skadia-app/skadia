package enrichment

import (
	"context"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Most cases here compare the ways that a track is matched to across a tile
// border with the ways it is matched to against one graph that holds all ways.
// The ways are told apart by their surface: a track follows an asphalt way,
// and an unconnected gravel way runs 16 m south of it.

// borderTestAt is the point eastM metres east of the border and northM metres
// north of the fixture latitude.
func borderTestAt(eastM, northM float64) graph.Coord {
	return graph.Coord{
		Lat: borderTestLat + northM/geo.MetersPerDegreeLat,
		Lon: borderTestLng + eastM/(geo.MetersPerDegreeLat*math.Cos(borderTestLat*math.Pi/180)),
	}
}

func borderTestPoints(coords ...graph.Coord) []resampledPoint {
	pts := make([]resampledPoint, len(coords))
	for i, c := range coords {
		pts[i] = resampledPoint{c.Lat, c.Lon}
	}
	return pts
}

func matchBorderTestTrack(t *testing.T, graphAt func(lat, lng float64) *graph.Graph, pts []resampledPoint) []trackPointMatch {
	t.Helper()
	matches, _, err := matchTrack(context.Background(), graphAt, pts)
	if err != nil {
		t.Fatalf("matchTrack: %v", err)
	}
	return matches
}

// matchedSurfaces is the surface of the way under every track point, "-"
// where there is no way.
func matchedSurfaces(matches []trackPointMatch) []string {
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = "-"
		if m.OnWay {
			out[i] = m.Surface
		}
	}
	return out
}

// requireWaysAsWithoutBorder matches the track against the tiles and against
// one graph with all ways, and compares the ways.
func requireWaysAsWithoutBorder(t *testing.T, reader *routing.TiledGraphReader, oneGraph *graph.Graph, pts []resampledPoint) []trackPointMatch {
	t.Helper()
	got := matchBorderTestTrack(t, reader.GraphAt, pts)
	if !slices.ContainsFunc(got, func(m trackPointMatch) bool { return m.NewTile }) {
		t.Fatal("fixture: the track does not change tiles")
	}
	want := matchedSurfaces(matchBorderTestTrack(t, (&routing.SingleGraphReader{G: oneGraph}).GraphAt, pts))
	if surfaces := matchedSurfaces(got); !slices.Equal(surfaces, want) {
		t.Errorf("across the tile border:\n got  %v\n want %v (as without a border)", surfaces, want)
	}
	return got
}

// borderTestDrift is a track along the followed way that leaves it 12 m
// before the border and from there on runs 9 m south of it, 7 m from the
// gravel way. Leaving the followed edge for an unconnected way costs 3 in the
// log score of the matcher, passing a node 0.5. The gravel way gains less than
// 3 and more than 2.5 behind the border: the track stays on asphalt only if
// the step over the border costs nothing.
func borderTestDrift(t *testing.T) []resampledPoint {
	t.Helper()
	stream := borderTestStream(borderTestLng-0.0010, borderTestLng+0.00176, func(lng float64) float64 {
		if lng < borderTestLng-0.00012 {
			return 0
		}
		return 9
	})
	pts := resampleStreamPoints(stream, surfaceResampleM)
	var gain, gainBehindBorder float64
	for _, pt := range pts {
		south := (borderTestLat - pt.lat) * geo.MetersPerDegreeLat
		better := (south*south - (16-south)*(16-south)) / 200
		gain += max(0, better)
		if pt.lng >= borderTestLng {
			gainBehindBorder += better
		}
	}
	if gainBehindBorder <= 2.5 || gain >= 3 {
		t.Fatalf("fixture: the gravel way fits better by %.2f, behind the border by %.2f, want less than 3 and more than 2.5", gain, gainBehindBorder)
	}
	return pts
}

func requireAllOn(t *testing.T, matches []trackPointMatch, surface string) {
	t.Helper()
	for i, m := range matches {
		if !m.OnWay || m.Surface != surface {
			t.Fatalf("point %d is matched to %q, want %s for all points", i, m.Surface, surface)
		}
	}
}

// The gravel way carries the number behind the border that the followed way
// has before it. Equal numbers of two tiles say nothing.
func TestMatchTrack_EqualNumbersOfTwoTilesAreNoMatch(t *testing.T) {
	followed := borderTestWay(1, 0, "asphalt", "", 0, borderTestLng-0.0011, borderTestLng+0.0030)
	beside := borderTestWay(2, 16, "gravel", "", 0, borderTestLng-0.0011, borderTestLng+0.0030)
	west, east := []graph.RawWay{followed, beside}, []graph.RawWay{beside, followed}
	reader := borderTestTiles(t, west, east)

	southOfTheWay := borderTestLat - 16/geo.MetersPerDegreeLat
	if w, e := edgeNumberUnder(t, reader.GraphAt, borderTestLat, borderTestLng-0.0005), edgeNumberUnder(t, reader.GraphAt, southOfTheWay, borderTestLng+0.0005); w != e {
		t.Fatalf("fixture: followed way west has number %d, the gravel way east has %d, want equal", w, e)
	}
	got := requireWaysAsWithoutBorder(t, reader, graph.BuildFromWays(west, nil), borderTestDrift(t))
	requireAllOn(t, got, "asphalt")
}

// A tile built from older or newer data has a node on the followed way, 30 m
// before the border, that the other one lacks.
func TestMatchTrack_NodeNearTheBorderInOneTileOnly(t *testing.T) {
	start, node, end := borderTestLng-0.0011, borderTestLng-0.0003, borderTestLng+0.0030
	whole := borderTestWay(1, 0, "asphalt", "", 0, start, end)
	split := borderTestWay(1, 0, "asphalt", "", 0, start, node, end)
	beside := borderTestWay(2, 16, "gravel", "", 0, start, end)
	// Ties the ways together: BuildFromWays drops small groups.
	link := borderTestPath(4, "ground", "", 0, graph.Coord{Lat: borderTestLat, Lon: start}, borderTestAt(-160, -16))
	link2 := borderTestPath(5, "ground", "", 0, borderTestAt(-160, -16), graph.Coord{Lat: borderTestLat - 16/geo.MetersPerDegreeLat, Lon: start})
	for _, oneway := range []bool{true, false} {
		for name, tiles := range map[string][2]graph.RawWay{
			"in the tile before the border": {split, whole},
			"in the tile behind the border": {whole, split},
		} {
			west, east := tiles[0], tiles[1]
			west.Tags.Oneway, east.Tags.Oneway = oneway, oneway
			reader := borderTestTiles(t, []graph.RawWay{west, beside, link, link2}, []graph.RawWay{beside, east, link, link2})
			got := requireWaysAsWithoutBorder(t, reader, graph.BuildFromWays([]graph.RawWay{whole, beside, link, link2}, nil), borderTestDrift(t))
			if t.Failed() {
				t.Fatalf("node %s, one-way = %v", name, oneway)
			}
			requireAllOn(t, got, "asphalt")
		}
	}
}

// Both ways end 40 m before the border and other ways go on 40 m behind it. The
// step over the border joins two points with some without a way between them,
// and the gravel way behind the border has the number of the asphalt way before
// it.
func TestMatchTrack_NoWayAtTheBorder(t *testing.T) {
	way := func(id int64, surface string, fromM, toM, northM float64) graph.RawWay {
		return borderTestPath(id, surface, "", 0, borderTestAt(fromM, northM), borderTestAt(toM, northM))
	}
	before := []graph.RawWay{way(1, "asphalt", -120, -40, 0), way(2, "gravel", -120, -40, -16)}
	behind := []graph.RawWay{way(3, "gravel", 40, 140, -16), way(4, "asphalt", 40, 140, 0)}
	reader := borderTestTiles(t, slices.Concat(before, behind), slices.Concat(behind, before))
	pts := resampleStreamPoints(borderTestStreamAlong(borderTestAt(-110, -6.5), borderTestAt(130, -6.5)), surfaceResampleM)

	got := requireWaysAsWithoutBorder(t, reader, graph.BuildFromWays(slices.Concat(before, behind), nil), pts)
	var without int
	for i, m := range got {
		if m.OnWay {
			if m.Surface != "asphalt" {
				t.Errorf("point %d is matched to %q, want asphalt", i, m.Surface)
			}
			if m.NewTile && got[i-1].OnWay {
				t.Error("fixture: there is a way at the border")
			}
			continue
		}
		without++
	}
	if without == 0 || without > 4 {
		t.Fatalf("fixture: %d points without a way, want a gap that the matcher bridges", without)
	}
}

// Without a tile behind the border the track is on no way there.
func TestMatchTrack_TileBehindTheBorderIsMissing(t *testing.T) {
	way := borderTestWay(1, 0, "asphalt", "hiking", 40, borderTestLng-borderTestReach, borderTestLng+borderTestReach)
	reader := borderTestReader(t, borderTestTile{borderTestLat, borderTestLng - 0.5, []graph.RawWay{way}})
	stream := borderTestStream(borderTestLng-0.0011, borderTestLng+0.0011, func(float64) float64 { return 0 })
	pts := resampleStreamPoints(stream, surfaceResampleM)
	got := matchBorderTestTrack(t, reader.GraphAt, pts)
	for i, m := range got {
		if west := pts[i].lng < borderTestLng; m.OnWay != west {
			t.Errorf("point %d (west = %v): on a way = %v", i, west, m.OnWay)
		}
	}
	starts, tags1, _ := buildMatchedEdgeRanges(got)
	border := firstPointBehind(t, pts, borderTestLng)
	if want := []int{0, border}; !slices.Equal(starts, want) || tags1[1] != 0 {
		t.Errorf("stretches start at %v, tags %v, want %v without tags behind the border", starts, tags1, want)
	}
}

// The track cuts the corner of a missing tile for less than 50 m. The step
// joins the tiles before and behind it, which touch only at their corner.
func TestMatchTrack_TileBetweenTwoOthersIsMissing(t *testing.T) {
	// The ways run north-east, 15 m south-east of the corner.
	at := func(along, right float64) graph.Coord {
		s := math.Sqrt2 / 2
		eastM, northM := along*s+right*s+15*s, along*s-right*s-15*s
		return graph.Coord{
			Lat: borderTestParallel + northM/geo.MetersPerDegreeLat,
			Lon: borderTestLng + eastM/(geo.MetersPerDegreeLat*math.Cos(borderTestParallel*math.Pi/180)),
		}
	}
	followed := borderTestPath(1, "asphalt", "", 0, at(-200, 0), at(200, 0))
	beside := borderTestPath(2, "gravel", "", 0, at(-200, 16), at(200, 16))
	southWest, northEast := []graph.RawWay{followed, beside}, []graph.RawWay{beside, followed}
	reader := borderTestReader(t,
		borderTestTile{borderTestParallel - 0.5, borderTestLng - 0.5, southWest},
		borderTestTile{borderTestParallel + 0.5, borderTestLng + 0.5, northEast})
	pts := resampleStreamPoints(borderTestStreamAlong(at(-100, 0), at(-25, 0), at(-25, 9), at(120, 9)), surfaceResampleM)

	var missing int
	for i, m := range matchBorderTestTrack(t, reader.GraphAt, pts) {
		if reader.GraphAt(pts[i].lat, pts[i].lng) == nil {
			missing++
		} else if m.Surface != "asphalt" {
			t.Errorf("point %d is matched to %q, want asphalt", i, m.Surface)
		}
	}
	if missing == 0 || missing > 4 {
		t.Fatalf("fixture: %d points without a tile, want a gap that the matcher bridges", missing)
	}
}

// Far from the border the new tile holds some ways and lacks others. A step
// from there must not favour the ways it holds. Points this far apart occur
// in segments with few points.
func TestMatchTrack_StepFromOutsideTheOverlap(t *testing.T) {
	junction := borderTestAt(-2900, 0)
	whole := borderTestPath(1, "asphalt", "", 0, borderTestAt(-3500, 0), borderTestAt(300, 0))
	split := borderTestPath(1, "asphalt", "", 0, borderTestAt(-3500, 0), junction, borderTestAt(300, 0))
	whole.Tags.Oneway, split.Tags.Oneway = false, false
	// Joins the followed way at a junction that the eastern tile lacks.
	joining := borderTestPath(2, "gravel", "", 0, borderTestAt(-3500, -96), junction)
	reader := borderTestTiles(t, []graph.RawWay{split, joining}, []graph.RawWay{whole})
	// 7 m from the gravel way, 9 m from the asphalt one, then on asphalt.
	pts := borderTestPoints(borderTestAt(-3000, -9), borderTestAt(10, 0))

	got := requireWaysAsWithoutBorder(t, reader, graph.BuildFromWays([]graph.RawWay{split, joining}, nil), pts)
	if want := []string{"gravel", "asphalt"}; !slices.Equal(matchedSurfaces(got), want) {
		t.Errorf("matched to %v, want %v", matchedSurfaces(got), want)
	}
}

// The eastern tile was built from other data, in which the followed way has a
// new ID or course. A path that leaves it at a junction before the border and
// goes on 5 m beside it is the same in both tiles. Changing to the path costs
// 0.5 at the junction, and it fits the track only a little worse. If only the
// followed way had to pay for the step over the border, the path would win.
func TestMatchTrack_FollowedWayChangedInTheNewTile(t *testing.T) {
	followed := func(id int64, northM float64) graph.RawWay {
		return borderTestPath(id, "asphalt", "", 0, borderTestAt(-120, northM), borderTestAt(-30, northM), borderTestAt(120, northM))
	}
	beside := borderTestPath(2, "gravel", "", 0, borderTestAt(-30, 0), borderTestAt(-15, -5), borderTestAt(120, -5))
	west := []graph.RawWay{followed(1, 0), beside}
	pts := resampleStreamPoints(borderTestStreamAlong(borderTestAt(-100, 0), borderTestAt(100, 0)), surfaceResampleM)
	for _, tc := range []struct {
		name string
		east graph.RawWay
	}{
		{"a new ID", followed(3, 0)},
		{"a line 2 m away", followed(1, 2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := borderTestTiles(t, west, []graph.RawWay{beside, tc.east})
			got := requireWaysAsWithoutBorder(t, reader, graph.BuildFromWays(west, nil), pts)
			requireAllOn(t, got, "asphalt")
		})
	}
}

// A candidate of the old tile is stood for by the edges of the same way in the
// new tile that pass through its foot point. The track point lies 9 m south of
// the way, its foot point 5 m before the border.
func TestCrossTiles_Counterparts(t *testing.T) {
	path := func(id int64, points ...graph.Coord) graph.RawWay {
		return borderTestPath(id, "asphalt", "", 0, points...)
	}
	straight := func(id int64, northM float64) graph.RawWay {
		return path(id, borderTestAt(-120, northM), borderTestAt(120, northM))
	}
	twoWay := straight(1, 0)
	twoWay.Tags.Oneway = false
	for _, tc := range []struct {
		name string
		east []graph.RawWay
		want int
	}{
		{"the same line", []graph.RawWay{straight(1, 0)}, 1},
		{"a line that two simplifications may have moved", []graph.RawWay{straight(1, 0.85)}, 1},
		{"a line farther away", []graph.RawWay{straight(1, 1.2)}, 0},
		{"stored in the opposite direction", []graph.RawWay{path(1, borderTestAt(120, 0), borderTestAt(-120, 0))}, 1},
		{"both directions", []graph.RawWay{twoWay}, 2},
		{"another way in its place", []graph.RawWay{straight(2, 0)}, 0},
		{"another way crossing at the foot point", []graph.RawWay{straight(1, 0), path(2, borderTestAt(-5, -60), borderTestAt(-5, 60))}, 1},
		{"split elsewhere", []graph.RawWay{path(1, borderTestAt(-120, 0), borderTestAt(-8, 0), borderTestAt(120, 0))}, 1},
		{"split at the foot point", []graph.RawWay{path(1, borderTestAt(-120, 0), borderTestAt(-5, 0), borderTestAt(120, 0))}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := borderTestTiles(t, []graph.RawWay{straight(1, 0)}, tc.east)
			at := borderTestPoints(borderTestAt(-5, -9))[0]
			west, east := reader.GraphAt(at.lat, at.lng), reader.GraphAt(at.lat, borderTestLng+0.5)
			before := graph.FindNearEdges(west, at.lat, at.lng)
			if len(before) != 1 {
				t.Fatalf("fixture: %d candidates before the border, want 1", len(before))
			}
			if got := len(crossTiles(west, before, at, east)[0]); got != tc.want {
				t.Errorf("%d counterparts, want %d", got, tc.want)
			}
			// Without way IDs nothing says which edges belong together.
			west.EdgeOSMIdx, west.OSMIDPool = nil, nil
			east.EdgeOSMIdx, east.OSMIDPool = nil, nil
			if got := len(crossTiles(west, before, at, east)[0]); got != 0 {
				t.Errorf("%d counterparts without way IDs, want none", got)
			}
		})
	}
}

// The step over a border is scored in the new tile: from the best counterpart,
// and as unconnected without one, even if the numbers of the edges agree.
func TestTileCrossing_TransitionLogProb(t *testing.T) {
	from, to := resampledPoint{borderTestLat, borderTestLng - 0.00005}, resampledPoint{borderTestLat, borderTestLng + 0.00005}
	old := makeCandidate(7, 1, 2, 0, "asphalt", "path")
	next := makeCandidate(7, 1, 2, 0, "asphalt", "path")
	neighbour := makeCandidate(8, 2, 3, 0, "asphalt", "path")
	apart := makeCandidate(9, 4, 5, 0, "asphalt", "path")
	unconnected := disconnectedLogProb(from, to)
	for _, tc := range []struct {
		name     string
		crossing tileCrossing
		want     float64
	}{
		{"within one tile", nil, 0},
		{"no counterpart", tileCrossing{nil}, unconnected},
		{"the counterpart is the next edge", tileCrossing{{next}}, 0},
		{"the counterpart shares a node with it", tileCrossing{{neighbour}}, -0.5},
		{"the counterpart is not connected to it", tileCrossing{{apart}}, unconnected},
		{"the best counterpart counts", tileCrossing{{apart, neighbour, next}}, 0},
	} {
		if got := tc.crossing.transitionLogProb(0, old, next, from, to); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The tile cache may drop a tile and load it again while a track is matched,
// and the tile may be built anew in between, with other numbers. The match
// stays the same.
func TestMatchTrack_TileIsReplacedMeanwhile(t *testing.T) {
	followed := borderTestWay(1, 0, "asphalt", "", 0, borderTestLng-0.0012, borderTestLng+0.0012)
	beside := borderTestWay(2, 16, "gravel", "", 0, borderTestLng-0.0012, borderTestLng+0.0012)
	ways, renumbered := []graph.RawWay{followed, beside}, []graph.RawWay{beside, followed}
	first := borderTestTiles(t, ways, ways)
	// The track drifts 9 m south, 7 m from the gravel way, for its last part.
	drift := func(lng float64) float64 {
		if lng < borderTestLng-0.0006 {
			return 0
		}
		return 9
	}

	t.Run("within the tile", func(t *testing.T) {
		pts := resampleStreamPoints(borderTestStream(borderTestLng-0.0011, borderTestLng-0.0001, drift), surfaceResampleM)
		want := matchBorderTestTrack(t, first.GraphAt, pts)
		requireAllOn(t, want, "asphalt")
		for name, later := range map[string]*routing.TiledGraphReader{
			"loaded again": borderTestTiles(t, ways, ways),
			"built anew":   borderTestTiles(t, renumbered, ways),
		} {
			var calls int
			got := matchBorderTestTrack(t, func(lat, lng float64) *graph.Graph {
				if calls++; calls > len(pts)/2 {
					return later.GraphAt(lat, lng)
				}
				return first.GraphAt(lat, lng)
			}, pts)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: matched to %v, want %v as with one graph", name, matchedSurfaces(got), matchedSurfaces(want))
			}
		}
	})

	t.Run("while the track is in another tile", func(t *testing.T) {
		later := borderTestTiles(t, renumbered, ways)
		var beenEast bool
		graphAt := func(lat, lng float64) *graph.Graph {
			if lng >= borderTestLng {
				beenEast = true
			}
			if beenEast {
				return later.GraphAt(lat, lng)
			}
			return first.GraphAt(lat, lng)
		}
		// There on the followed way, back 9 m south of it.
		pts := resampleStreamPoints(borderTestStreamAlong(
			borderTestAt(-60, 0), borderTestAt(40, 0), borderTestAt(40, -9), borderTestAt(-60, -9)), surfaceResampleM)
		requireAllOn(t, matchBorderTestTrack(t, graphAt, pts), "asphalt")
	})
}

// firstPointBehind returns the index of the first track point at or east of a
// longitude.
func firstPointBehind(t *testing.T, pts []resampledPoint, lng float64) int {
	t.Helper()
	i := slices.IndexFunc(pts, func(pt resampledPoint) bool { return pt.lng >= lng })
	if i < 0 {
		t.Fatalf("fixture: no track point east of %.5f", lng)
	}
	return i
}

// The analysis cuts a track into stretches. A change of tiles starts a new
// one, whether the way goes on or not and whatever numbers the tiles use, and
// each stretch has the tags of the tile that serves it.
func TestTrackStretches_AcrossTileBorder(t *testing.T) {
	west, east := borderTestLng-borderTestReach, borderTestLng+borderTestReach
	pts := resampleStreamPoints(borderTestStream(borderTestLng-0.0011, borderTestLng+0.0011, func(float64) float64 { return 0 }), surfaceResampleM)
	border := firstPointBehind(t, pts, borderTestLng)

	way := borderTestWay(1, 0, "gravel", "hiking", 40, west, east)
	twoWay := way
	twoWay.Tags.Oneway = false
	harder := borderTestWay(1, 0, "gravel", "alpine_hiking", 40, west, east)
	wooded := borderTestWay(1, 0, "gravel", "hiking", 80, west, east)
	before := borderTestWay(1, 0, "gravel", "hiking", 40, west, borderTestLng)
	after := borderTestWay(2, 0, "gravel", "hiking", 40, borderTestLng, east)

	for _, tc := range []struct {
		name       string
		west, east []graph.RawWay
	}{
		{"one way under one number", []graph.RawWay{way}, []graph.RawWay{way}},
		{"one way under two numbers", []graph.RawWay{way}, []graph.RawWay{borderTestFiller(3, 2), borderTestFiller(4, 2), way}},
		{"one two-way way", []graph.RawWay{twoWay}, []graph.RawWay{twoWay}},
		{"two ways under one number", []graph.RawWay{before, after}, []graph.RawWay{after, before}},
		{"the tiles disagree on the difficulty only", []graph.RawWay{way}, []graph.RawWay{harder}},
		{"the tiles disagree on the forest share only", []graph.RawWay{way}, []graph.RawWay{wooded}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := borderTestTiles(t, tc.west, tc.east)
			starts, tags1, tags2 := buildMatchedEdgeRanges(matchBorderTestTrack(t, reader.GraphAt, pts))
			if want := []int{0, border}; !slices.Equal(starts, want) {
				t.Fatalf("stretches start at %v, want %v", starts, want)
			}
			for i, x := range []float64{-0.0005, 0.0005} {
				under := graph.FindNearEdges(reader.GraphAt(borderTestLat, borderTestLng+x), borderTestLat, borderTestLng+x)[0]
				if tags1[i] != under.Tags1 || tags2[i] != under.Tags2 {
					t.Errorf("stretch %d has the tags %#x and %#x, want those of its tile, %#x and %#x", i, tags1[i], tags2[i], under.Tags1, under.Tags2)
				}
			}
		})
	}
}

// A segment follows an asphalt path over a tile border and drifts towards an
// unconnected gravel path shortly before it. The suggestion for the segment
// is the same as against one graph that holds both paths, however the tiles
// number them.
func TestSuggestSegmentEnrichment_AcrossTileBorder(t *testing.T) {
	followed := borderTestWay(1, 0, "asphalt", "", 0, borderTestLng-borderTestReach, borderTestLng+borderTestReach)
	parallel := borderTestWay(2, 16, "gravel", "", 0, borderTestLng-borderTestReach, borderTestLng+borderTestReach)
	// From 5 m before the border the segment runs 9 m south of the followed
	// path, 7 m from the parallel one.
	drift := func(lng float64) float64 {
		if lng < borderTestLng-0.00005 {
			return 0
		}
		return 9
	}
	stream := borderTestStream(borderTestLng-0.0011, borderTestLng+0.0008, drift)
	coords := make([]orb.Point, len(stream))
	for i, sp := range stream {
		coords[i] = orb.Point{*sp.Lng, *sp.Lat}
	}

	// The graph matches every point, so the database fallback is not reached
	// and no database is passed.
	suggest := func(t *testing.T, reader routing.GraphReader) *SegmentEnrichmentResponse {
		t.Helper()
		resp, err := SuggestSegmentEnrichment(context.Background(), nil, coords, reader)
		if err != nil {
			t.Fatalf("SuggestSegmentEnrichment: %v", err)
		}
		return resp
	}

	all := []graph.RawWay{followed, parallel}
	reference := suggest(t, &routing.SingleGraphReader{G: graph.BuildFromWays(all, nil)})
	if reference.Surface == nil || reference.Surface.Dominant != "Asphalt" || reference.Surface.Mixed ||
		len(reference.Surface.Distribution) != 1 || reference.CoveragePct != 1 {
		t.Fatalf("suggestion without a tile border = %+v (surface %+v), want asphalt only", reference, reference.Surface)
	}

	for _, tc := range []struct {
		name string
		east []graph.RawWay
	}{
		{"tiles number the ways alike", all},
		{"eastern tile numbers both ways higher", []graph.RawWay{borderTestFiller(3, 2), borderTestFiller(4, 2), followed, parallel}},
		{"eastern tile gives the number of the followed way to the parallel one", []graph.RawWay{parallel, followed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := borderTestTiles(t, all, tc.east)
			if n := len(borderTestCrossings(t, reader, stream)); n != 1 {
				t.Fatalf("fixture: the segment changes tiles %d times, want once", n)
			}
			if got := suggest(t, reader); !reflect.DeepEqual(got, reference) {
				t.Errorf("suggestion across the tile border = %+v (surface %+v), want %+v (surface %+v)",
					got, got.Surface, reference, reference.Surface)
			}
		})
	}
}
