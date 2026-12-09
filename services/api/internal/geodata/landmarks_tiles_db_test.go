package geodata

import (
	"context"
	"os"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Two neighbouring synthetic tiles sharing one border node, so that the
// landmark preprocessing has a connected graph to work on.
const (
	lmTileWest uint32 = (47+90)*360 + (8 + 180)
	lmTileEast uint32 = (47+90)*360 + (9 + 180)
)

// writeLandmarkPhaseTiles writes the two tiles into dir.
func writeLandmarkPhaseTiles(t *testing.T, dir string) {
	t.Helper()
	for i, id := range []uint32{lmTileWest, lmTileEast} {
		lon := int32(85000000 + i*5000000)
		g := &graph.Graph{
			TileID:    id,
			NodeCount: 3,
			EdgeCount: 4,
			Offsets:   []uint32{0, 1, 3, 4},
			Targets:   []uint32{1, 0, 2, 1},
			EdgeDist:  []uint32{100, 100, 200, 200},
			EdgeTags1: []uint64{0, 0, 0, 0},
			EdgeTags2: []uint64{0, 0, 0, 0},
			NodeLat:   []int32{475000000, 475000000, 475500000},
			NodeLon:   []int32{lon, lon + 5000000, lon + 2500000},
			NodeEle:   []int32{500, 600, 700},
			IsBorder:  []bool{true, true, false},
		}
		g.BorderIndex = graph.BuildBorderNodeIndex([]uint32{0, 1}, g.NodeLat, g.NodeLon)
		if err := graph.Serialize(g, graph.TileFilePath(dir, id)); err != nil {
			t.Fatal(err)
		}
	}
}

// The landmark phase over real tiles: a completed preprocessing records the
// row present; one whose write of a tile fails records it failed, so that
// the data does not count as current and the next run tries again.
func TestLandmarksPhase_TileWriteFailureRecordsFailed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		blockTile bool
	}{
		{"all tiles written", false},
		{"a tile write fails", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStepEnv(t)
			setTileRow(t, e.h.tx, "47_8", "v1")
			writeLandmarkPhaseTiles(t, e.dirs.Routing)
			if tc.blockTile {
				// The tile is rewritten through <tile>.tmp: a directory there
				// makes its rewrite fail while the tile stays readable.
				if err := os.Mkdir(graph.TileFilePath(e.dirs.Routing, lmTileWest)+".tmp", 0o755); err != nil {
					t.Fatal(err)
				}
			}
			wrote := map[CellKind]bool{KindRoutingTile: true}
			w, err := e.steps.LandmarksPhase(&routing.GraphManager{})(context.Background(), e.h.rep, wrote)
			row, ok := landmarksRow(t, e.h.tx)
			if !w || !ok {
				t.Fatalf("phase did not run: %v %v row %v", w, err, ok)
			}
			if !tc.blockTile {
				if err != nil || row.State != ArtifactPresent || !wrote[KindRoutingLandmarks] {
					t.Fatalf("complete run: %v row %+v", err, row)
				}
				return
			}
			if stepCode(err) != CodeLandmarksFailed {
				t.Fatalf("error %v, want %s", err, CodeLandmarksFailed)
			}
			if row.State != ArtifactFailed || row.Error == nil || row.Error.Code != CodeLandmarksFailed {
				t.Fatalf("row %+v", row)
			}
			if n := landmarkFailures(row.Error); n != 1 {
				t.Fatalf("failures %d", n)
			}
			if wrote[KindRoutingLandmarks] {
				t.Fatal("failed landmarks reported as written")
			}
		})
	}
}
