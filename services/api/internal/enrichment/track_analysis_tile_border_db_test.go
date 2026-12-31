package enrichment

import (
	"math"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Most tile-border fixtures lie on a west-east line that crosses the meridian
// between two tiles, far from any other test geometry. The others cross the
// parallel between two rows of tiles, or pass the corner where four meet.
//
// Every tile numbers its nodes and edges on its own, and it also holds the
// ways of a narrow strip beyond its border. A track that crosses the border
// is therefore matched against two graphs with unrelated numbers: one way may
// carry different numbers on the two sides, and two ways may carry the same.
const (
	borderTestLat = -27.4
	borderTestLng = -112.0
	// Ways reach this far to both sides of the border, about 119 m.
	borderTestReach = 0.0012
	// The parallel between two rows of tiles, for the fixtures that cross a
	// border northwards.
	borderTestParallel = -27.0
)

// borderTestPath is a one-way path through the given points. One-way keeps
// one edge per stretch, so that the fixture decides every edge number.
func borderTestPath(osmID int64, surface, sacScale string, forestPct int, coords ...graph.Coord) graph.RawWay {
	return graph.RawWay{
		OSMID:      osmID,
		Coords:     coords,
		Tags:       graph.RawTags{Highway: "path", Surface: surface, SacScale: sacScale, Oneway: true},
		Enrichment: graph.RawEnrichment{ForestPct: forestPct},
	}
}

// borderTestWay is a path along the fixture latitude, southM metres south of
// it, through the given longitudes.
func borderTestWay(osmID int64, southM float64, surface, sacScale string, forestPct int, lngs ...float64) graph.RawWay {
	coords := make([]graph.Coord, len(lngs))
	for i, lng := range lngs {
		coords[i] = graph.Coord{Lat: borderTestLat - southM/geo.MetersPerDegreeLat, Lon: lng}
	}
	return borderTestPath(osmID, surface, sacScale, forestPct, coords...)
}

// borderTestFiller is a way away from the track. Listed first, it takes the
// lowest numbers of a tile and shifts those of the ways under the track. It
// has as many nodes as the largest group of connected ways in the fixture
// (nodes), because BuildFromWays drops smaller groups.
func borderTestFiller(osmID int64, nodes int) graph.RawWay {
	lngs := make([]float64, nodes)
	for i := range lngs {
		lngs[i] = borderTestLng + float64(i)*0.0002
	}
	return borderTestWay(osmID, 400+float64(osmID), "sand", "", 0, lngs...)
}

// borderTestStream follows the fixture latitude from westLng to eastLng with
// a point about every 5 m. southM shifts the point at a longitude south.
func borderTestStream(westLng, eastLng float64, southM func(lng float64) float64) []EnrichmentStreamPoint {
	lengthM := (eastLng - westLng) * math.Cos(borderTestLat*math.Pi/180) * geo.MetersPerDegreeLat
	n := int(lengthM/5) + 1
	stream := make([]EnrichmentStreamPoint, n)
	for i := range n {
		lng := westLng + (eastLng-westLng)*float64(i)/float64(n-1)
		lat := borderTestLat - southM(lng)/geo.MetersPerDegreeLat
		stream[i] = EnrichmentStreamPoint{Lat: &lat, Lng: &lng}
	}
	return stream
}

// borderTestStreamAlong follows the line through the given points with a
// point about every 5 m.
func borderTestStreamAlong(line ...graph.Coord) []EnrichmentStreamPoint {
	var stream []EnrichmentStreamPoint
	add := func(lat, lng float64) {
		stream = append(stream, EnrichmentStreamPoint{Lat: &lat, Lng: &lng})
	}
	add(line[0].Lat, line[0].Lon)
	for i := 1; i < len(line); i++ {
		from, to := line[i-1], line[i]
		steps := int(geo.DistanceHaversine(from.Lat, from.Lon, to.Lat, to.Lon)/5) + 1
		for k := 1; k <= steps; k++ {
			f := float64(k) / float64(steps)
			add(from.Lat+(to.Lat-from.Lat)*f, from.Lon+(to.Lon-from.Lon)*f)
		}
	}
	return stream
}

// borderTestTile is one tile of a fixture: a point inside it, and its ways in
// the order in which the tile numbers them.
type borderTestTile struct {
	lat, lng float64
	ways     []graph.RawWay
}

// borderTestReader writes the tiles and returns the reader that serves them
// the way the running process does: one graph per tile, picked by the
// position of each track point.
func borderTestReader(t *testing.T, tiles ...borderTestTile) *routing.TiledGraphReader {
	t.Helper()
	dir := t.TempDir()
	for _, tile := range tiles {
		g := graph.BuildFromWays(tile.ways, nil)
		g.TileID = graph.TileIDFromCoord(tile.lat, tile.lng)
		if err := graph.Serialize(g, graph.TileFilePath(dir, g.TileID)); err != nil {
			t.Fatalf("write tile: %v", err)
		}
	}
	return routing.NewTiledGraphReader(dir, 100_000_000)
}

// borderTestTiles writes the two tiles next to the fixture meridian.
func borderTestTiles(t *testing.T, west, east []graph.RawWay) *routing.TiledGraphReader {
	t.Helper()
	return borderTestReader(t,
		borderTestTile{borderTestLat, borderTestLng - 0.5, west},
		borderTestTile{borderTestLat, borderTestLng + 0.5, east})
}

// borderTestCrossings returns the pairs of consecutive track points that are
// served by different tiles, in the order of the track.
func borderTestCrossings(t *testing.T, reader *routing.TiledGraphReader, stream []EnrichmentStreamPoint) [][2]resampledPoint {
	t.Helper()
	pts := resampleStreamPoints(stream, surfaceResampleM)
	var crossings [][2]resampledPoint
	for i := 1; i < len(pts); i++ {
		before, after := reader.GraphAt(pts[i-1].lat, pts[i-1].lng), reader.GraphAt(pts[i].lat, pts[i].lng)
		if before == nil || after == nil {
			t.Fatalf("no tile under track point %d or its predecessor", i)
		}
		if before != after {
			crossings = append(crossings, [2]resampledPoint{pts[i-1], pts[i]})
		}
	}
	return crossings
}

// analyseBorderTestTrack stores the analysis of the track against the graphs
// that graphAt serves and returns the activity and its stored rows. pool
// seeds and reads; the analysis has its own connection, bound to the account.
func analyseBorderTestTrack(
	t *testing.T,
	pool *pgxpool.Pool,
	graphAt func(lat, lng float64) *graph.Graph,
	stream []EnrichmentStreamPoint,
) (string, []string) {
	t.Helper()
	activityID := insertTrackAnalysisActivity(t, pool, "")
	var userID string
	if err := pool.QueryRow(t.Context(), `SELECT user_id FROM activities WHERE id = $1`, activityID).Scan(&userID); err != nil {
		t.Fatalf("read account: %v", err)
	}
	program, accounts := strict.Open(t)
	db := &database.DB{Pool: program, Accounts: accounts}
	if err := enrichTrackAnalysisGraph(dbaccount.As(t.Context(), userID), db, graphAt, activityID, stream, bothTrackAnalyses); err != nil {
		t.Fatalf("enrichTrackAnalysisGraph: %v", err)
	}
	return activityID, readEnrichmentRows(t, pool, activityID)
}

// borderTestReference analyses the track against one graph that holds all
// ways and returns the stored rows. No track point may be equally near two
// ways: which of them the matcher then takes depends on the order of the
// candidates, and that order differs from graph to graph.
func borderTestReference(
	t *testing.T,
	pool *pgxpool.Pool,
	stream []EnrichmentStreamPoint,
	all []graph.RawWay,
	checkReference func(t *testing.T, got map[string]storedEnrichment),
) []string {
	t.Helper()
	oneGraph := graph.BuildFromWays(all, nil)
	for i, pt := range resampleStreamPoints(stream, surfaceResampleM) {
		near := graph.FindNearEdges(oneGraph, pt.lat, pt.lng)
		if len(near) > 1 && near[1].DistM-near[0].DistM < 0.01 {
			t.Fatalf("fixture: track point %d is equally near two ways (%.3f m and %.3f m)", i, near[0].DistM, near[1].DistM)
		}
	}
	referenceID, reference := analyseBorderTestTrack(t, pool, func(float64, float64) *graph.Graph { return oneGraph }, stream)
	checkReference(t, readStoredEnrichments(t, pool, referenceID))
	if t.Failed() {
		t.Fatalf("analysis without a tile border is not as expected: %v", reference)
	}
	return reference
}

// requireAnalysisAsWithoutBorder analyses the track against the tiles of the
// reader and compares the stored rows with the analysis against one graph
// that holds all ways. The track must change tiles wantCrossings times.
func requireAnalysisAsWithoutBorder(
	t *testing.T,
	stream []EnrichmentStreamPoint,
	all []graph.RawWay,
	checkReference func(t *testing.T, got map[string]storedEnrichment),
	reader *routing.TiledGraphReader,
	wantCrossings int,
) {
	t.Helper()
	pool := testdb.Open(t)
	reference := borderTestReference(t, pool, stream, all, checkReference)
	if got := len(borderTestCrossings(t, reader, stream)); got != wantCrossings {
		t.Fatalf("fixture: the track changes tiles %d times, want %d", got, wantCrossings)
	}
	_, got := analyseBorderTestTrack(t, pool, reader.GraphAt, stream)
	if !slices.Equal(got, reference) {
		t.Errorf("analysis across the tile border:\n got  %v\n want %v (as without a border)", got, reference)
	}
}

// edgeNumberUnder returns the number that the graph serving a point gives to
// the way under it.
func edgeNumberUnder(t *testing.T, graphAt func(lat, lng float64) *graph.Graph, lat, lng float64) uint32 {
	t.Helper()
	g := graphAt(lat, lng)
	if g == nil {
		t.Fatalf("no graph at %.5f, %.5f", lat, lng)
	}
	near := graph.FindNearEdges(g, lat, lng)
	if len(near) == 0 || near[0].DistM > 0.5 {
		t.Fatalf("no way under %.5f, %.5f: %+v", lat, lng, near)
	}
	return near[0].EdgeIdx
}

type borderTestCase struct {
	name string
	// west and east are the ways of the two tiles in the order in which the
	// tiles number them. nil for east means the same order as in west.
	west, east []graph.RawWay
	// wantEqualNumbers says whether two numbers are equal: the one of the
	// western tile for the way on the fixture latitude at the last western
	// track point, and the one of the eastern tile for the way there at the
	// first eastern track point.
	wantEqualNumbers bool
}

// runBorderTestCases analyses the track once against one graph that holds all
// ways, and then against each pair of tiles. The stored analysis must not
// depend on where the tile border runs or on how the tiles number their ways.
func runBorderTestCases(
	t *testing.T,
	stream []EnrichmentStreamPoint,
	all []graph.RawWay,
	checkReference func(t *testing.T, got map[string]storedEnrichment),
	cases []borderTestCase,
) {
	pool := testdb.Open(t)
	reference := borderTestReference(t, pool, stream, all, checkReference)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			east := tc.east
			if east == nil {
				east = tc.west
			}
			reader := borderTestTiles(t, tc.west, east)
			crossings := borderTestCrossings(t, reader, stream)
			if len(crossings) != 1 {
				t.Fatalf("fixture: the track changes tiles %d times, want once", len(crossings))
			}
			westPt, eastPt := crossings[0][0], crossings[0][1]
			westNumber := edgeNumberUnder(t, reader.GraphAt, borderTestLat, westPt.lng)
			eastNumber := edgeNumberUnder(t, reader.GraphAt, borderTestLat, eastPt.lng)
			if (westNumber == eastNumber) != tc.wantEqualNumbers {
				t.Fatalf("edge numbers at the border: west %d, east %d, want equal = %v",
					westNumber, eastNumber, tc.wantEqualNumbers)
			}

			_, got := analyseBorderTestTrack(t, pool, reader.GraphAt, stream)
			if !slices.Equal(got, reference) {
				t.Errorf("analysis across the tile border:\n got  %v\n want %v (as without a border)", got, reference)
			}
		})
	}
}

// requirePercentageNear checks a stored share with a tolerance for the
// position of the resampled points.
func requirePercentageNear(t *testing.T, got map[string]storedEnrichment, key string, want, tolerance float64) {
	t.Helper()
	e, ok := got[key]
	if !ok {
		t.Errorf("%s missing in %v", key, got)
		return
	}
	if math.Abs(e.percentage-want) > tolerance {
		t.Errorf("%s = %.1f, want %.1f ± %.1f", key, e.percentage, want, tolerance)
	}
}

// A gravel mountain path in forest ends at the tile border, where an asphalt
// path without forest goes on. Half of the track is forest and mountain path,
// whatever numbers the two tiles give to the two ways.
func TestTrackAnalysisGraph_TileBorderBetweenTwoWays(t *testing.T) {
	western := borderTestWay(1, 0, "gravel", "mountain_hiking", 80, borderTestLng-borderTestReach, borderTestLng)
	eastern := borderTestWay(2, 0, "asphalt", "", 0, borderTestLng, borderTestLng+borderTestReach)
	onTheWays := func(float64) float64 { return 0 }
	// About 109 m west and 99 m east of the border; no resampled point falls
	// on the node at the border, where both ways are equally near.
	stream := borderTestStream(borderTestLng-0.0011, borderTestLng+0.0010, onTheWays)

	checkReference := func(t *testing.T, got map[string]storedEnrichment) {
		requirePercentageNear(t, got, "surface/gravel", 52, 5)
		requirePercentageNear(t, got, "surface/asphalt", 48, 5)
		requirePercentageNear(t, got, "sac_scale/T2", 52, 5)
		requirePercentageNear(t, got, "forest_pct/", 0.8*52, 5)
	}

	runBorderTestCases(t, stream, []graph.RawWay{western, eastern}, checkReference, []borderTestCase{
		{
			name: "tiles number the ways alike",
			west: []graph.RawWay{western, eastern},
		},
		{
			name: "eastern tile numbers both ways higher",
			west: []graph.RawWay{western, eastern},
			east: []graph.RawWay{borderTestFiller(3, 3), western, eastern},
		},
		{
			// Western way: number 0 in the western tile. Eastern way: number
			// 0 in the eastern tile.
			name:             "tiles give the same number to different ways",
			west:             []graph.RawWay{western, eastern},
			east:             []graph.RawWay{eastern, western},
			wantEqualNumbers: true,
		},
	})
}

// Two unconnected parallel paths cross the tile border 16 m apart. The track
// follows the asphalt one and drifts towards the gravel one for its last
// 80 m. Within one tile that is too short to outweigh the change to an
// unconnected way, so the track stays on asphalt; the tile border must not
// make the change free.
func TestTrackAnalysisGraph_TileBorderAlongOneWay(t *testing.T) {
	followed := borderTestWay(1, 0, "asphalt", "", 0, borderTestLng-borderTestReach, borderTestLng+borderTestReach)
	parallel := borderTestWay(2, 16, "gravel", "", 0, borderTestLng-borderTestReach, borderTestLng+borderTestReach)
	// From 5 m before the border the track runs 9 m south of the followed
	// way, 7 m from the parallel one.
	drift := func(lng float64) float64 {
		if lng < borderTestLng-0.00005 {
			return 0
		}
		return 9
	}
	stream := borderTestStream(borderTestLng-0.0011, borderTestLng+0.0008, drift)

	checkReference := func(t *testing.T, got map[string]storedEnrichment) {
		requirePercentageNear(t, got, "surface/asphalt", 100, 0.01)
		if _, ok := got["surface/gravel"]; ok {
			t.Errorf("track matched to the parallel way: %v", got)
		}
	}

	runBorderTestCases(t, stream, []graph.RawWay{followed, parallel}, checkReference, []borderTestCase{
		{
			name:             "tiles number the ways alike",
			west:             []graph.RawWay{followed, parallel},
			wantEqualNumbers: true,
		},
		{
			name: "eastern tile numbers both ways higher",
			west: []graph.RawWay{followed, parallel},
			east: []graph.RawWay{borderTestFiller(3, 2), borderTestFiller(4, 2), followed, parallel},
		},
		{
			// Followed way: number 0 in the western tile. Parallel way:
			// number 0 in the eastern tile.
			name: "eastern tile gives the number of the followed way to the parallel one",
			west: []graph.RawWay{followed, parallel},
			east: []graph.RawWay{parallel, followed},
		},
	})
}

// The same two parallel paths as above, turned north: they cross the parallel
// between two rows of tiles 16 m apart, and the track drifts from the western
// one towards the eastern one shortly before the border.
func TestTrackAnalysisGraph_TileBorderNorthwards(t *testing.T) {
	const lng = borderTestLng - 0.4
	metresEast := func(m float64) float64 {
		return m / (math.Cos(borderTestParallel*math.Pi/180) * geo.MetersPerDegreeLat)
	}
	northwards := func(osmID int64, eastM float64, surface string) graph.RawWay {
		return borderTestPath(osmID, surface, "", 0,
			graph.Coord{Lat: borderTestParallel - borderTestReach, Lon: lng + metresEast(eastM)},
			graph.Coord{Lat: borderTestParallel + borderTestReach, Lon: lng + metresEast(eastM)})
	}
	followed, parallel := northwards(1, 0, "asphalt"), northwards(2, 16, "gravel")
	// On the followed way up to 5 m before the border, from there 9 m east of
	// it, 7 m from the parallel one.
	stream := borderTestStreamAlong(
		graph.Coord{Lat: borderTestParallel - 0.0010, Lon: lng},
		graph.Coord{Lat: borderTestParallel - 0.00005, Lon: lng},
		graph.Coord{Lat: borderTestParallel - 0.00005, Lon: lng + metresEast(9)},
		graph.Coord{Lat: borderTestParallel + 0.0007, Lon: lng + metresEast(9)})

	checkReference := func(t *testing.T, got map[string]storedEnrichment) {
		requirePercentageNear(t, got, "surface/asphalt", 100, 0.01)
		if _, ok := got["surface/gravel"]; ok {
			t.Errorf("track matched to the parallel way: %v", got)
		}
	}

	south := []graph.RawWay{followed, parallel}
	for _, tc := range []struct {
		name  string
		north []graph.RawWay
	}{
		{"tiles number the ways alike", south},
		{"northern tile numbers both ways higher", []graph.RawWay{borderTestFiller(3, 2), borderTestFiller(4, 2), followed, parallel}},
		{"northern tile gives the number of the followed way to the parallel one", []graph.RawWay{parallel, followed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := borderTestReader(t,
				borderTestTile{borderTestParallel - 0.5, lng, south},
				borderTestTile{borderTestParallel + 0.5, lng, tc.north})
			requireAnalysisAsWithoutBorder(t, stream, south, checkReference, reader, 1)
		})
	}
}

// A track runs out over a tile border and back over it on the same two ways.
// Both tiles give the same number to the way on their own side, so each
// crossing joins two different ways under one number.
func TestTrackAnalysisGraph_TileBorderThereAndBack(t *testing.T) {
	western := borderTestWay(1, 0, "gravel", "mountain_hiking", 80, borderTestLng-borderTestReach, borderTestLng)
	eastern := borderTestWay(2, 0, "asphalt", "", 0, borderTestLng, borderTestLng+borderTestReach)
	lat := borderTestLat
	// About 109 m west of the border, 99 m east of it, and back to 87 m west.
	stream := borderTestStreamAlong(
		graph.Coord{Lat: lat, Lon: borderTestLng - 0.0011},
		graph.Coord{Lat: lat, Lon: borderTestLng + 0.0010},
		graph.Coord{Lat: lat, Lon: borderTestLng - 0.00088})

	checkReference := func(t *testing.T, got map[string]storedEnrichment) {
		requirePercentageNear(t, got, "surface/gravel", 50, 5)
		requirePercentageNear(t, got, "surface/asphalt", 50, 5)
		requirePercentageNear(t, got, "sac_scale/T2", 50, 5)
		requirePercentageNear(t, got, "forest_pct/", 0.8*50, 5)
	}

	reader := borderTestTiles(t, []graph.RawWay{western, eastern}, []graph.RawWay{eastern, western})
	for i, crossing := range borderTestCrossings(t, reader, stream) {
		first := edgeNumberUnder(t, reader.GraphAt, lat, crossing[0].lng)
		second := edgeNumberUnder(t, reader.GraphAt, lat, crossing[1].lng)
		if first != second {
			t.Fatalf("fixture: crossing %d joins edge numbers %d and %d, want equal numbers for the two ways", i, first, second)
		}
	}
	requireAnalysisAsWithoutBorder(t, stream, []graph.RawWay{western, eastern}, checkReference, reader, 2)
}

// A track runs around the corner where four tiles meet and passes through
// all of them. A new way starts at every border, and every tile numbers the
// ways so that the way after a border carries the number of the way before
// it.
func TestTrackAnalysisGraph_TileCorner(t *testing.T) {
	const dLat, dLng = 0.0006, 0.0007 // about 67 m and 69 m
	at := func(north, east float64) graph.Coord {
		return graph.Coord{Lat: borderTestParallel + north*dLat, Lon: borderTestLng + east*dLng}
	}
	// South of the corner eastwards, east of it northwards, north of it
	// westwards. The ways end on the borders and at the two bends.
	nodes := []graph.Coord{at(-1, -1), at(-1, 0), at(-1, 1), at(0, 1), at(1, 1), at(1, 0), at(1, -1)}
	ways := []graph.RawWay{
		borderTestPath(1, "gravel", "mountain_hiking", 80, nodes[0], nodes[1]),
		borderTestPath(2, "asphalt", "", 0, nodes[1], nodes[2]),
		borderTestPath(3, "ground", "demanding_mountain_hiking", 0, nodes[2], nodes[3]),
		borderTestPath(4, "compacted", "", 100, nodes[3], nodes[4]),
		borderTestPath(5, "gravel", "mountain_hiking", 0, nodes[4], nodes[5]),
		borderTestPath(6, "asphalt", "", 60, nodes[5], nodes[6]),
	}
	// A tile that lists the ways from the n-th one on gives number 0 to it.
	from := func(n int) []graph.RawWay { return slices.Concat(ways[n:], ways[:n]) }
	reader := borderTestReader(t,
		borderTestTile{borderTestParallel - 0.5, borderTestLng - 0.5, from(0)},
		borderTestTile{borderTestParallel - 0.5, borderTestLng + 0.5, from(1)},
		borderTestTile{borderTestParallel + 0.5, borderTestLng + 0.5, from(2)},
		borderTestTile{borderTestParallel + 0.5, borderTestLng - 0.5, from(3)})

	// The track starts and ends a few metres inside the outer ways.
	stream := borderTestStreamAlong(
		at(-1, -0.93), nodes[2], nodes[4], at(1, -0.9))

	crossings := borderTestCrossings(t, reader, stream)
	for i, crossing := range crossings {
		var numbers [2]uint32
		for k, pt := range crossing {
			near := graph.FindNearEdges(reader.GraphAt(pt.lat, pt.lng), pt.lat, pt.lng)
			if len(near) == 0 || near[0].DistM > 0.5 {
				t.Fatalf("fixture: no way under the track at crossing %d: %+v", i, near)
			}
			numbers[k] = near[0].EdgeIdx
		}
		if numbers[0] != numbers[1] {
			t.Fatalf("fixture: crossing %d joins edge numbers %d and %d, want equal numbers for the two ways", i, numbers[0], numbers[1])
		}
	}

	checkReference := func(t *testing.T, got map[string]storedEnrichment) {
		requirePercentageNear(t, got, "surface/gravel", 33, 5)
		requirePercentageNear(t, got, "surface/asphalt", 33, 5)
		requirePercentageNear(t, got, "surface/ground", 17, 5)
		requirePercentageNear(t, got, "surface/compacted", 17, 5)
		requirePercentageNear(t, got, "sac_scale/T2", 33, 5)
		requirePercentageNear(t, got, "sac_scale/T3", 17, 5)
	}
	requireAnalysisAsWithoutBorder(t, stream, ways, checkReference, reader, 3)
}
