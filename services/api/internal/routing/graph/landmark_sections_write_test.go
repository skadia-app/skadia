package graph

import (
	"os"
	"strings"
	"testing"
)

// writeLandmarkTestTiles writes two small tiles into dir and returns their
// scan results and one distance array per tile for a landmark set.
func writeLandmarkTestTiles(t *testing.T, dir string) ([]TileScanResult, map[uint32][]float32) {
	t.Helper()
	var tiles []TileScanResult
	dists := make(map[uint32][]float32)
	for i, id := range []uint32{100, 101} {
		lon := int32(80000000 + i*10000000)
		g := &Graph{
			TileID:    id,
			NodeCount: 3,
			EdgeCount: 2,
			Offsets:   []uint32{0, 1, 2, 2},
			Targets:   []uint32{1, 2},
			EdgeDist:  []uint32{100, 200},
			EdgeTags1: []uint64{0, 0},
			EdgeTags2: []uint64{0, 0},
			NodeLat:   []int32{470000000, 470000000, 470500000},
			NodeLon:   []int32{lon, lon + 1000000, lon + 500000},
			NodeEle:   []int32{500, 600, 700},
		}
		if err := Serialize(g, TileFilePath(dir, id)); err != nil {
			t.Fatal(err)
		}
		scan, err := ScanTileForLandmarks(TileFilePath(dir, id))
		if err != nil {
			t.Fatal(err)
		}
		tiles = append(tiles, *scan)
		d := make([]float32, int(g.NodeCount)*LandmarksPerSet)
		for j := range d {
			d[j] = float32(id) + float32(j)
		}
		dists[id] = d
	}
	return tiles, dists
}

// landmarkDistOf returns the first distance of node 0 in set of the tile, or
// ok false when the tile has no such section.
func landmarkDistOf(t *testing.T, dir string, id uint32, set LandmarkSetID) (float32, bool) {
	t.Helper()
	g, err := DeserializeMmap(TileFilePath(dir, id))
	if err != nil {
		t.Fatal(err)
	}
	defer g.closeMmap()
	d := g.LandmarkDists(set, 0)
	if d == nil {
		return 0, false
	}
	return d[0], true
}

func TestWriteLandmarkSectionsForSet_WritesEveryTile(t *testing.T) {
	dir := t.TempDir()
	tiles, dists := writeLandmarkTestTiles(t, dir)
	meta := &LandmarkMetaData{LandmarkCount: 1}
	if err := WriteLandmarkSectionsForSet(dir, tiles, meta, SectionLandmarkDistA, dists); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint32{100, 101} {
		if d, ok := landmarkDistOf(t, dir, id, LandmarkSetA); !ok || d != dists[id][0] {
			t.Fatalf("tile %d: set A %v %v", id, d, ok)
		}
	}
}

// A tile whose rewrite fails does not stop the others, but the write as a
// whole fails: its landmark data is incomplete.
func TestWriteLandmarkSectionsForSet_FailedTileFailsTheWrite(t *testing.T) {
	dir := t.TempDir()
	tiles, dists := writeLandmarkTestTiles(t, dir)
	// Serialize writes <tile>.tmp and renames it: a directory there makes the
	// rewrite of tile 100 fail while the tile itself stays readable.
	if err := os.Mkdir(TileFilePath(dir, 100)+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	meta := &LandmarkMetaData{LandmarkCount: 1}
	err := WriteLandmarkSectionsForSet(dir, tiles, meta, SectionLandmarkDistA, dists)
	if err == nil {
		t.Fatal("no error after a failed tile write")
	}
	if msg := err.Error(); !strings.Contains(msg, "1 of 2 tiles failed") || !strings.Contains(msg, "tile 100") {
		t.Fatalf("error %q", msg)
	}
	if _, ok := landmarkDistOf(t, dir, 100, LandmarkSetA); ok {
		t.Fatal("tile 100 has set A")
	}
	if d, ok := landmarkDistOf(t, dir, 101, LandmarkSetA); !ok || d != dists[101][0] {
		t.Fatalf("tile 101 not written: %v %v", d, ok)
	}
}

// A tile that cannot be loaded for the rewrite fails the write as well.
func TestWriteLandmarkSectionsForSet_UnreadableTileFailsTheWrite(t *testing.T) {
	dir := t.TempDir()
	tiles, dists := writeLandmarkTestTiles(t, dir)
	if err := os.Remove(TileFilePath(dir, 100)); err != nil {
		t.Fatal(err)
	}
	meta := &LandmarkMetaData{LandmarkCount: 1}
	err := WriteLandmarkSectionsForSet(dir, tiles, meta, SectionLandmarkDistA, dists)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 tiles failed") {
		t.Fatalf("error %v", err)
	}
	if _, ok := landmarkDistOf(t, dir, 101, LandmarkSetA); !ok {
		t.Fatal("tile 101 not written")
	}
}

// A later set carries the earlier ones over; a tile without distances for
// the set is left alone and is no failure.
func TestWriteLandmarkSectionsForSet_CarriesEarlierSetsOver(t *testing.T) {
	dir := t.TempDir()
	tiles, dists := writeLandmarkTestTiles(t, dir)
	meta := &LandmarkMetaData{LandmarkCount: 1}
	if err := WriteLandmarkSectionsForSet(dir, tiles, meta, SectionLandmarkDistA, dists); err != nil {
		t.Fatal(err)
	}
	setB := map[uint32][]float32{101: dists[101]}
	if err := WriteLandmarkSectionsForSet(dir, tiles, meta, SectionLandmarkDistB, setB); err != nil {
		t.Fatal(err)
	}
	if _, ok := landmarkDistOf(t, dir, 101, LandmarkSetA); !ok {
		t.Fatal("tile 101 lost set A")
	}
	if _, ok := landmarkDistOf(t, dir, 101, LandmarkSetB); !ok {
		t.Fatal("tile 101 has no set B")
	}
	if _, ok := landmarkDistOf(t, dir, 100, LandmarkSetB); ok {
		t.Fatal("tile 100 has set B")
	}
}

// The preprocessing rewrites the tiles, but reads nothing anew from the map
// data: the version of the content has to stay that of the build.
func TestWriteLandmarkSectionsForSet_KeepsTheContentVersion(t *testing.T) {
	dir := t.TempDir()
	tiles, dists := writeLandmarkTestTiles(t, dir)
	path := TileFilePath(dir, 101)
	g, err := Deserialize(path)
	if err != nil {
		t.Fatal(err)
	}
	g.Content = 7
	if err := Serialize(g, path); err != nil {
		t.Fatal(err)
	}
	if err := WriteLandmarkSectionsForSet(dir, tiles, &LandmarkMetaData{LandmarkCount: 1}, SectionLandmarkDistA, dists); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uint32]uint16{100: 0, 101: 7} {
		if format, content, err := TileVersions(TileFilePath(dir, id)); err != nil || format != FormatVersion || content != want {
			t.Errorf("tile %d: format %d, content %d, %v, want content %d", id, format, content, err, want)
		}
	}
}
