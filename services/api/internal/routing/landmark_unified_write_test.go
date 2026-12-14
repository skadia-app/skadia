package routing

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Two neighbouring synthetic tiles sharing one border node, joined by
// passable edges.
const (
	lmTestTileWest uint32 = (47+90)*360 + (8 + 180)
	lmTestTileEast uint32 = (47+90)*360 + (9 + 180)
)

func writeLandmarkTestTiles(t *testing.T, dir string) {
	t.Helper()
	writeLandmarkTestTilesWithDist(t, dir, 100)
}

// writeLandmarkTestTilesWithDist writes the test tiles with dist (cm) as the
// length of their first edge pair; the node count does not depend on it.
func writeLandmarkTestTilesWithDist(t *testing.T, dir string, dist uint32) {
	t.Helper()
	for i, id := range []uint32{lmTestTileWest, lmTestTileEast} {
		lon := int32(85000000 + i*5000000)
		g := &graph.Graph{
			TileID:    id,
			NodeCount: 3,
			EdgeCount: 4,
			Offsets:   []uint32{0, 1, 3, 4},
			Targets:   []uint32{1, 0, 2, 1},
			EdgeDist:  []uint32{dist, dist, 200, 200},
			EdgeTags1: []uint64{15, 15, 15, 15}, // highway=track: passable, so distances depend on dist
			EdgeTags2: []uint64{0, 0, 0, 0},
			NodeLat:   []int32{475000000, 475000000, 475500000},
			NodeLon:   []int32{lon, lon + 5000000, lon + 2500000},
			NodeEle:   []int32{500, 600, 700},
			IsBorder:  []bool{true, true, false},
			// Fixed, so that tiles written at different moments are equal.
			BuildTime: time.Unix(1_700_000_000, 0),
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

// tileWithoutPreprocessingTime returns the tile file of dir with the
// landmark preprocessing time in its landmark metadata and the file
// checksum over it set to zero. Two runs on the same graph write the same
// tile apart from these bytes; the time has a resolution of one second, so
// it differs whenever the runs fall on both sides of a second boundary.
func tileWithoutPreprocessingTime(t *testing.T, dir string, id uint32) []byte {
	t.Helper()
	data, err := os.ReadFile(graph.TileFilePath(dir, id))
	if err != nil {
		t.Fatal(err)
	}
	n := int(binary.LittleEndian.Uint16(data[60:62]))
	for i := range n {
		off := graph.HeaderSize + i*12
		if binary.LittleEndian.Uint16(data[off:off+2]) != graph.SectionLandmarkMeta {
			continue
		}
		// The offset is 48 bits wide; the preprocessing time is the last 8
		// of the 276 bytes of the metadata.
		start := int(binary.LittleEndian.Uint64(append(slices.Clone(data[off+2:off+8]), 0, 0)))
		length := int(binary.LittleEndian.Uint32(data[off+8 : off+12]))
		if length != 276 {
			t.Fatalf("tile %d: landmark metadata has %d bytes, want 276", id, length)
		}
		field := data[start+length-8 : start+length]
		// A recent Unix time shows that the bytes are still the time field.
		if ts := time.Unix(int64(binary.LittleEndian.Uint64(field)), 0); time.Since(ts) < 0 || time.Since(ts) > time.Minute {
			t.Fatalf("tile %d: landmark metadata ends in %v, not in the preprocessing time", id, ts)
		}
		clear(field)
		clear(data[len(data)-4:])
		return data
	}
	t.Fatalf("tile %d has no landmark metadata", id)
	return nil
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

// A retry after the tiles were rebuilt with the same node count but other
// edge lengths does not reuse the checkpoints of the old graph: the tiles
// end up as a fresh run on the new tiles writes them.
func TestRunUnifiedLandmarkPreprocessing_RetryOnAnotherGraphRecomputes(t *testing.T) {
	dir := t.TempDir()
	writeLandmarkTestTiles(t, dir)
	blocker := graph.TileFilePath(dir, lmTestTileWest) + ".tmp"
	if err := os.Mkdir(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := RunUnifiedLandmarkPreprocessing(context.Background(), dir, nil, nil); err == nil {
		t.Fatal("no error after failed tile writes")
	}
	if landmarkCheckpoints(t, dir) == 0 {
		t.Fatal("no checkpoints kept")
	}

	// The tiles are rebuilt: same nodes, other edge lengths.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	writeLandmarkTestTilesWithDist(t, dir, 5000)
	if _, err := RunUnifiedLandmarkPreprocessing(context.Background(), dir, nil, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}

	fresh := t.TempDir()
	writeLandmarkTestTilesWithDist(t, fresh, 5000)
	if _, err := RunUnifiedLandmarkPreprocessing(context.Background(), fresh, nil, nil); err != nil {
		t.Fatalf("fresh run: %v", err)
	}
	for _, id := range []uint32{lmTestTileWest, lmTestTileEast} {
		got := tileWithoutPreprocessingTime(t, dir, id)
		want := tileWithoutPreprocessingTime(t, fresh, id)
		if !bytes.Equal(got, want) {
			t.Fatalf("tile %d after the retry differs from a fresh run on the rebuilt tiles", id)
		}
	}
}

// A checkpoint is read back only under its own key; a file of another key
// or without the header (an older format) is stale.
func TestLoadDijkstraCheckpoint_Key(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "landmark_checkpoint_S0_L00.bin")
	cfg := LandmarkCostConfigs[0]
	key := landmarkCheckpointKey([32]byte{1}, cfg, 7)
	costs := []float32{0, 1.5, 3}
	if err := saveDijkstraCheckpoint(path, key, costs); err != nil {
		t.Fatal(err)
	}
	got, err := loadDijkstraCheckpoint(path, key, 3)
	if err != nil || !slices.Equal(got, costs) {
		t.Fatalf("same key: %v %v", got, err)
	}
	for name, other := range map[string]checkpointKey{
		"graph":    landmarkCheckpointKey([32]byte{2}, cfg, 7),
		"cost set": landmarkCheckpointKey([32]byte{1}, LandmarkCostConfigs[1], 7),
		"landmark": landmarkCheckpointKey([32]byte{1}, cfg, 8),
	} {
		if _, err := loadDijkstraCheckpoint(path, other, 3); !errors.Is(err, errCheckpointStale) {
			t.Fatalf("other %s: %v", name, err)
		}
	}
	if _, err := loadDijkstraCheckpoint(path, key, 4); err == nil || errors.Is(err, errCheckpointStale) {
		t.Fatalf("other node count: %v", err)
	}
	// A file of the format without header (just the costs).
	if err := os.WriteFile(path, make([]byte, 3*4), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDijkstraCheckpoint(path, key, 3); !errors.Is(err, errCheckpointStale) {
		t.Fatalf("headerless file: %v", err)
	}
}

// The graph fingerprint changes with an edge's length and cost factor, and
// stays for an equal graph.
func TestGraphFingerprint(t *testing.T) {
	csr := func() *graph.UnifiedCSR {
		return &graph.UnifiedCSR{
			NodeCount: 2, EdgeCount: 2, Offsets: []uint32{0, 1, 2},
			Edges: []graph.PrecomputedEdge{{Target: 1, Dist: 100, CostFactor: 1}, {Target: 0, Dist: 100, CostFactor: 1, DeltaEle: -3}},
		}
	}
	base := graphFingerprint(csr())
	if graphFingerprint(csr()) != base {
		t.Fatal("equal graphs differ")
	}
	for name, change := range map[string]func(*graph.UnifiedCSR){
		"dist":        func(c *graph.UnifiedCSR) { c.Edges[0].Dist = 101 },
		"cost factor": func(c *graph.UnifiedCSR) { c.Edges[1].CostFactor = 1.5 },
		"elevation":   func(c *graph.UnifiedCSR) { c.Edges[1].DeltaEle = 3 },
		"target":      func(c *graph.UnifiedCSR) { c.Edges[0].Target = 0 },
	} {
		c := csr()
		change(c)
		if graphFingerprint(c) == base {
			t.Fatalf("a changed %s keeps the fingerprint", name)
		}
	}
}
