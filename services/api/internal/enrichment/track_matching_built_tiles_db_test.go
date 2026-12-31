package enrichment

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The cases here depend on where the tile build splits a way into edges, so
// they build their tiles from ways in the database. The build makes a node at
// the ends of a way, where ways meet, and halfway round a closed way. Beyond
// BorderBuffer (0.02°, 1,976 m here) a tile lacks the ways of its neighbour
// and with them the nodes where these meet a longer way.

// builtTestWay is a path through points given in metres east of the border
// and north of the fixture latitude. It can be used in both directions.
type builtTestWay struct {
	id      int64
	surface string
	points  [][2]float64
}

func (w builtTestWay) reversed() builtTestWay {
	w.points = slices.Clone(w.points)
	slices.Reverse(w.points)
	return w
}

// withBuiltTestWays runs build while the database holds the given ways.
func withBuiltTestWays(t *testing.T, ways []builtTestWay, build func()) {
	t.Helper()
	pool, ctx := testdb.Open(t), context.Background()
	ids := make([]int64, len(ways))
	for i, w := range ways {
		ids[i] = w.id
	}
	remove := func() {
		if _, err := pool.Exec(ctx, `DELETE FROM osm_ways WHERE osm_id = ANY($1)`, ids); err != nil {
			t.Errorf("remove ways: %v", err)
		}
	}
	defer remove()
	for _, w := range ways {
		line := make([]string, len(w.points))
		for i, p := range w.points {
			c := borderTestAt(p[0], p[1])
			line[i] = fmt.Sprintf("%.7f %.7f", c.Lon, c.Lat)
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO osm_ways (osm_id, highway, surface, geom)
			VALUES ($1, 'path', $2, ST_GeomFromText($3, 4326))`,
			w.id, w.surface, "LINESTRING("+strings.Join(line, ", ")+")"); err != nil {
			t.Fatalf("insert way %d: %v", w.id, err)
		}
	}
	build()
}

// builtTestTiles builds the two tiles next to the border.
func builtTestTiles(t *testing.T, west, east []builtTestWay) *routing.TiledGraphReader {
	t.Helper()
	dir := t.TempDir()
	pool, _ := strict.Open(t)
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	for lng, ways := range map[float64][]builtTestWay{borderTestLng - 0.5: west, borderTestLng + 0.5: east} {
		withBuiltTestWays(t, ways, func() {
			if _, err := graph.BuildTile(ctx, pool, graph.TileIDFromCoord(borderTestLat, lng), dir, nil, nil, nil); err != nil {
				t.Fatalf("build tile: %v", err)
			}
		})
	}
	return routing.NewTiledGraphReader(dir, 100_000_000)
}

// builtTestGraph builds one graph for the area of both tiles.
func builtTestGraph(t *testing.T, ways []builtTestWay) *graph.Graph {
	t.Helper()
	bbox := [4]float64{borderTestLat - 0.5, borderTestLng - 0.5, borderTestLat + 0.5, borderTestLng + 0.5}
	pool, _ := strict.Open(t)
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	var g *graph.Graph
	withBuiltTestWays(t, ways, func() {
		var err error
		if g, err = graph.Build(ctx, pool, "", &bbox, nil, nil, nil); err != nil {
			t.Fatalf("build graph: %v", err)
		}
	})
	return g
}

const builtFollowed, builtBeside, builtSide = int64(-876543411), int64(-876543412), int64(-876543413)

// The track follows an asphalt way over the border and drifts towards an
// unconnected gravel way. It stays on asphalt only if the step over the
// border costs nothing (see borderTestDrift), although the two tiles split the
// asphalt way into different edges.
func TestMatchTrack_BuiltTilesSplitTheFollowedWayDifferently(t *testing.T) {
	beside := builtTestWay{builtBeside, "gravel", [][2]float64{{-200, -16}, {400, -16}}}
	for _, tc := range []struct {
		name     string
		followed builtTestWay
		side     builtTestWay
		// eastFollowed is the followed way as the eastern tile was built from,
		// where it differs.
		eastFollowed *builtTestWay
	}{
		{
			// Without the junction the western tile stores one straight edge.
			// The eastern one keeps the bend 5 m before the border, which is
			// 0.38 m off the line of the western tile, but more than 0.4 m off
			// the line from the start of the way to the junction.
			name:     "a junction behind the border that the western tile lacks",
			followed: builtTestWay{builtFollowed, "asphalt", [][2]float64{{-900, -0.38}, {-5, 0}, {3000, -0.76}, {5000, -0.38}}},
			side:     builtTestWay{builtSide, "ground", [][2]float64{{3000, -0.76}, {3050, 50}}},
		},
		{
			name:     "a junction before the border that the eastern tile lacks",
			followed: builtTestWay{builtFollowed, "asphalt", [][2]float64{{-5000, 0}, {-3000, 0}, {900, 0}}},
			side:     builtTestWay{builtSide, "ground", [][2]float64{{-3000, 0}, {-3050, 50}}},
		},
		{
			// The western tile sees no other way at the closed one and cuts it
			// halfway round, 20 m before the border. The eastern tile cuts it
			// at the junction instead.
			name:     "a closed way with a junction that the western tile lacks",
			followed: builtTestWay{builtFollowed, "asphalt", [][2]float64{{-500, 300}, {-500, 0}, {-20, 0}, {2500, 0}, {-500, 300}}},
			side:     builtTestWay{builtSide, "ground", [][2]float64{{2500, 0}, {2550, -50}}},
		},
		{
			// The way leaves the point 300 m before the border twice, eastwards
			// and at its end westwards. The western tile lacks the junction on
			// the loop between them.
			name:     "a way that touches itself",
			followed: builtTestWay{builtFollowed, "asphalt", [][2]float64{{-300, -400}, {-300, 0}, {2500, 0}, {2500, 500}, {-300, 500}, {-300, 0}, {-700, 0}}},
			side:     builtTestWay{builtSide, "ground", [][2]float64{{2500, 0}, {2550, -50}}},
		},
		{
			name:         "a way that the eastern tile stores in the opposite direction",
			followed:     builtTestWay{builtFollowed, "asphalt", [][2]float64{{-200, 0}, {400, 0}}},
			side:         builtTestWay{builtSide, "ground", [][2]float64{{400, 0}, {450, 50}}},
			eastFollowed: new(builtTestWay{builtFollowed, "asphalt", [][2]float64{{-200, 0}, {400, 0}}}.reversed()),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ways := []builtTestWay{tc.followed, beside, tc.side}
			east := slices.Clone(ways)
			if tc.eastFollowed != nil {
				east[0] = *tc.eastFollowed
			}
			got := requireWaysAsWithoutBorder(t, builtTestTiles(t, ways, east), builtTestGraph(t, ways), borderTestDrift(t))
			requireAllOn(t, got, "asphalt")
		})
	}
}

// An asphalt way runs out and back 12 m apart across the border and turns at
// a junction 3 km behind it. The track steps from one leg to the other over
// the border. With the junction the legs are two edges and a gravel way fits
// better; without it they are one edge, and changing legs costs nothing.
func TestMatchTrack_BuiltTilesOutAndBackOnOneWay(t *testing.T) {
	ways := []builtTestWay{
		{builtFollowed, "asphalt", [][2]float64{{6, 100}, {6, -100}, {3000, -100}, {3000, 200}, {-6, 200}, {-6, -100}}},
		{builtBeside, "gravel", [][2]float64{{-60, 5}, {60, 5}}},
		{builtSide, "ground", [][2]float64{{3000, -100}, {3050, -100}}},
	}
	reader, oneGraph := builtTestTiles(t, ways, ways), builtTestGraph(t, ways)
	pts := borderTestPoints(borderTestAt(-6, 0), borderTestAt(6, 0))

	// The tile behind the border knows the junction.
	got := requireWaysAsWithoutBorder(t, reader, oneGraph, pts)
	requireAllOn(t, got, "gravel")

	// On the way back the tile behind the border lacks it. A step over the
	// border is scored like any step within that tile, so the track goes where
	// it would go if this tile served both points.
	slices.Reverse(pts)
	got = matchBorderTestTrack(t, reader.GraphAt, pts)
	west := reader.GraphAt(borderTestLat, borderTestLng-0.5)
	want := matchBorderTestTrack(t, func(float64, float64) *graph.Graph { return west }, pts)
	if !slices.Equal(matchedSurfaces(got), matchedSurfaces(want)) {
		t.Errorf("westwards: matched to %v, want %v as within the western tile", matchedSurfaces(got), matchedSurfaces(want))
	}
}
