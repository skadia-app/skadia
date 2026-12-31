package enrichment

import (
	"math"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The tile-border fixtures lie on a west-east line that crosses the meridian
// between two tiles, far from any other test geometry.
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
)

// borderTestWay is a one-way path along the fixture latitude, southM metres
// south of it, through the given longitudes. One-way keeps one edge per
// stretch, so that the fixture decides every edge number.
func borderTestWay(osmID int64, southM float64, surface, sacScale string, forestPct int, lngs ...float64) graph.RawWay {
	coords := make([]graph.Coord, len(lngs))
	for i, lng := range lngs {
		coords[i] = graph.Coord{Lat: borderTestLat - southM/geo.MetersPerDegreeLat, Lon: lng}
	}
	return graph.RawWay{
		OSMID:      osmID,
		Coords:     coords,
		Tags:       graph.RawTags{Highway: "path", Surface: surface, SacScale: sacScale, Oneway: true},
		Enrichment: graph.RawEnrichment{ForestPct: forestPct},
	}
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

// borderTestTiles writes the two tiles next to the fixture meridian and
// returns the reader that serves them the way the running process does: one
// graph per tile, picked by the position of each track point.
func borderTestTiles(t *testing.T, west, east []graph.RawWay) *routing.TiledGraphReader {
	t.Helper()
	dir := t.TempDir()
	for _, tile := range []struct {
		lng  float64
		ways []graph.RawWay
	}{{borderTestLng - 0.5, west}, {borderTestLng + 0.5, east}} {
		g := graph.BuildFromWays(tile.ways, nil)
		g.TileID = graph.TileIDFromCoord(borderTestLat, tile.lng)
		if err := graph.Serialize(g, graph.TileFilePath(dir, g.TileID)); err != nil {
			t.Fatalf("write tile: %v", err)
		}
	}
	return routing.NewTiledGraphReader(dir, 100_000_000)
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
	// knownDefect is the reason why the comparison is skipped for now.
	knownDefect string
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
	program, accounts := strict.Open(t)
	db := &database.DB{Pool: program, Accounts: accounts}

	analyse := func(t *testing.T, graphAt func(lat, lng float64) *graph.Graph) (string, []string) {
		t.Helper()
		activityID := insertTrackAnalysisActivity(t, pool, "")
		var userID string
		if err := pool.QueryRow(t.Context(), `SELECT user_id FROM activities WHERE id = $1`, activityID).Scan(&userID); err != nil {
			t.Fatalf("read account: %v", err)
		}
		if err := enrichTrackAnalysisGraph(dbaccount.As(t.Context(), userID), db, graphAt, activityID, stream, bothTrackAnalyses); err != nil {
			t.Fatalf("enrichTrackAnalysisGraph: %v", err)
		}
		return activityID, readEnrichmentRows(t, pool, activityID)
	}

	oneGraph := graph.BuildFromWays(all, nil)
	referenceID, reference := analyse(t, func(float64, float64) *graph.Graph { return oneGraph })
	checkReference(t, readStoredEnrichments(t, pool, referenceID))
	if t.Failed() {
		t.Fatalf("analysis without a tile border is not as expected: %v", reference)
	}

	// The track points next to the border, one on either side.
	pts := resampleStreamPoints(stream, surfaceResampleM)
	lastWest := -1
	for i, pt := range pts {
		if pt.lng < borderTestLng {
			lastWest = i
		}
	}
	if lastWest < 1 || lastWest+2 >= len(pts) {
		t.Fatalf("track does not cross the border: last western point %d of %d", lastWest, len(pts))
	}
	westPt, eastPt := pts[lastWest], pts[lastWest+1]

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			east := tc.east
			if east == nil {
				east = tc.west
			}
			reader := borderTestTiles(t, tc.west, east)
			if reader.GraphAt(westPt.lat, westPt.lng) == reader.GraphAt(eastPt.lat, eastPt.lng) {
				t.Fatal("both sides of the border are served by the same tile")
			}
			westNumber := edgeNumberUnder(t, reader.GraphAt, borderTestLat, westPt.lng)
			eastNumber := edgeNumberUnder(t, reader.GraphAt, borderTestLat, eastPt.lng)
			if (westNumber == eastNumber) != tc.wantEqualNumbers {
				t.Fatalf("edge numbers at the border: west %d, east %d, want equal = %v",
					westNumber, eastNumber, tc.wantEqualNumbers)
			}
			if tc.knownDefect != "" {
				t.Skip(tc.knownDefect)
			}

			_, got := analyse(t, reader.GraphAt)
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
			knownDefect: "stretches are split by comparing edge numbers of different tiles: " +
				"the eastern way is stored with the forest share and difficulty of the western one",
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
			knownDefect: "the matcher recognises a way on the other side of a tile border only by equal " +
				"edge or node numbers: with other numbers the track changes to the parallel way at the border",
		},
	})
}
