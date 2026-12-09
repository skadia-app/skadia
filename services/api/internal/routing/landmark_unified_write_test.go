package routing

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Two neighbouring synthetic tiles sharing one border node.
const (
	lmTestTileWest uint32 = (47+90)*360 + (8 + 180)
	lmTestTileEast uint32 = (47+90)*360 + (9 + 180)
)

func writeLandmarkTestTiles(t *testing.T, dir string) {
	t.Helper()
	for i, id := range []uint32{lmTestTileWest, lmTestTileEast} {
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

// landmarkSetsOf returns the landmark distance sections (0-3) the tile file
// holds, read from its section directory.
func landmarkSetsOf(t *testing.T, dir string, id uint32) []int {
	t.Helper()
	data, err := os.ReadFile(graph.TileFilePath(dir, id))
	if err != nil {
		t.Fatal(err)
	}
	n := int(binary.LittleEndian.Uint16(data[60:62]))
	var sets []int
	for i := range n {
		off := graph.HeaderSize + i*12
		typ := binary.LittleEndian.Uint16(data[off : off+2])
		length := binary.LittleEndian.Uint32(data[off+8 : off+12])
		if typ >= graph.SectionLandmarkDistA && typ <= graph.SectionLandmarkDistD && length > 0 {
			sets = append(sets, int(typ-graph.SectionLandmarkDistA))
		}
	}
	return sets
}

func landmarkCheckpoints(t *testing.T, dir string) int {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "landmark_checkpoint_*.bin"))
	if err != nil {
		t.Fatal(err)
	}
	return len(m)
}

// A tile that cannot be rewritten fails the preprocessing, but the other
// tiles still receive all four sets, and the checkpoints stay so that the
// retry only writes again.
func TestRunUnifiedLandmarkPreprocessing_TileWriteFailure(t *testing.T) {
	dir := t.TempDir()
	writeLandmarkTestTiles(t, dir)
	// The tile is rewritten through <tile>.tmp: a directory there makes
	// every rewrite of the west tile fail while it stays readable.
	blocker := graph.TileFilePath(dir, lmTestTileWest) + ".tmp"
	if err := os.Mkdir(blocker, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := RunUnifiedLandmarkPreprocessing(context.Background(), dir, nil, nil)
	if err == nil {
		t.Fatal("no error after failed tile writes")
	}
	for _, want := range []string{"write sections set 0", "write sections set 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
	if got := landmarkSetsOf(t, dir, lmTestTileEast); len(got) != 4 {
		t.Fatalf("healthy tile has sets %v, want all four", got)
	}
	if got := landmarkSetsOf(t, dir, lmTestTileWest); len(got) != 0 {
		t.Fatalf("blocked tile has sets %v", got)
	}
	if landmarkCheckpoints(t, dir) == 0 {
		t.Fatal("checkpoints removed after a failed write")
	}

	// The cause is gone: the retry completes and removes the checkpoints.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := RunUnifiedLandmarkPreprocessing(context.Background(), dir, nil, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	for _, id := range []uint32{lmTestTileWest, lmTestTileEast} {
		if got := landmarkSetsOf(t, dir, id); len(got) != 4 {
			t.Fatalf("tile %d has sets %v after the retry", id, got)
		}
	}
	if n := landmarkCheckpoints(t, dir); n != 0 {
		t.Fatalf("%d checkpoints left after the retry", n)
	}
}
