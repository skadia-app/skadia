package coverage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/paulmach/orb"
	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

var testCore = orb.Bound{Min: orb.Point{8.0, 47.0}, Max: orb.Point{9.0, 48.0}}

// writeForest writes the forest layer of tile 47_8 filled with v.
func writeForest(t *testing.T, dir string, v uint8) {
	t.Helper()
	writeLayerValue(t, dir, LayerForest, v)
}

// writeLayerValue writes the file of a layer for the test tile, with one
// value in every cell.
func writeLayerValue(t *testing.T, dir, layer string, v uint8) {
	t.Helper()
	g := NewGrid(testCore, 500)
	for i := range g.Data {
		g.Data[i] = v
	}
	if err := WriteFCOV(filepath.Join(dir, layer, "47_8.bin"), fcovHeaderFromGrid(g), g.Data); err != nil {
		t.Fatal(err)
	}
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

// WriteFCOV replaces the file by rename: a mapping of the old file keeps
// the old content, and no temporary file stays behind.
func TestWriteFCOVReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	writeForest(t, dir, 1)
	path := filepath.Join(dir, LayerForest, "47_8.bin")
	before := inode(t, path)

	r, _ := NewDiskCoverageReader(dir, 16)
	defer r.Close()
	old, err := r.LoadLayer(LayerForest, graphpkg.TileIDFromCoord(47.5, 8.5))
	if err != nil {
		t.Fatal(err)
	}

	writeForest(t, dir, 2)
	if inode(t, path) == before {
		t.Fatal("file rewritten in place, want a new inode")
	}
	if old.cells.at(0, 0) != 1 {
		t.Fatalf("old mapping changed to %d", old.cells.at(0, 0))
	}
	entries, _ := os.ReadDir(filepath.Join(dir, LayerForest))
	if len(entries) != 1 {
		t.Fatalf("layer dir has %d entries, want 1", len(entries))
	}
	_, data, err := ReadFCOV(path)
	if err != nil || data[0] != 2 {
		t.Fatalf("new content: %v %v", data[:1], err)
	}
}

func TestWriteFCOVFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	writeForest(t, dir, 1)
	layerDir := filepath.Join(dir, LayerForest)
	if err := os.Chmod(layerDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(layerDir, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	g := NewGrid(testCore, 500)
	if err := WriteFCOV(filepath.Join(layerDir, "47_8.bin"), fcovHeaderFromGrid(g), g.Data); err == nil {
		t.Fatal("want error in a read-only directory")
	}
	_, data, err := ReadFCOV(filepath.Join(layerDir, "47_8.bin"))
	if err != nil || data[0] != 1 {
		t.Fatalf("old file damaged: %v", err)
	}
}

func TestDiskCoverageReaderResetMapsNewFile(t *testing.T) {
	dir := t.TempDir()
	writeForest(t, dir, 1)
	r, _ := NewDiskCoverageReader(dir, 16)
	r.retireDelay = 50 * time.Millisecond
	defer r.Close()
	ctx := context.Background()

	if v, _ := r.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5); v != 1 {
		t.Fatalf("before: %d", v)
	}
	held, _ := r.LoadLayer(LayerForest, graphpkg.TileIDFromCoord(47.5, 8.5))

	writeForest(t, dir, 7)
	if v, _ := r.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5); v != 1 {
		t.Fatalf("mapping should still show the old file before Reset, got %d", v)
	}
	r.Reset()
	if v, _ := r.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5); v != 7 {
		t.Fatalf("after Reset: %d, want 7", v)
	}
	// A grid a caller still holds stays readable until the retire delay.
	if held.cells.at(0, 0) != 1 {
		t.Fatal("held grid changed")
	}
}

func TestReloadableLifecycle(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "coverage")
	w := NewReloadable(dir, 16)
	defer w.Close()
	ctx := context.Background()
	tid := graphpkg.TileIDFromCoord(47.5, 8.5)

	if w.Loaded() || w.Reader() != nil {
		t.Fatal("loaded without directory")
	}
	if _, err := w.LoadLayer(LayerForest, tid); err != ErrNotLoaded {
		t.Fatalf("LoadLayer err = %v", err)
	}
	if _, err := w.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5); err != ErrNotLoaded {
		t.Fatalf("SamplePointByLayer err = %v", err)
	}
	if w.HasTile(LayerForest, tid) || w.BuildTimestamp() != "" {
		t.Fatal("unloaded handle reports data")
	}
	if res := w.SampleWay(orb.LineString{{8.5, 47.5}, {8.6, 47.6}}); res != (CoverageResult{}) {
		t.Fatalf("SampleWay = %+v", res)
	}
	if err := w.PreloadTile(ctx, tid); err != nil {
		t.Fatal(err)
	}

	// The first build creates the directory; Reload loads it.
	writeForest(t, dir, 3)
	if err := WriteBuildTimestamp(dir); err != nil {
		t.Fatal(err)
	}
	loaded, err := w.Reload()
	if err != nil || !loaded || !w.Loaded() {
		t.Fatalf("Reload = %v, %v", loaded, err)
	}
	if v, _ := w.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5); v != 3 {
		t.Fatalf("sample = %d", v)
	}
	if w.BuildTimestamp() == "" || !w.HasTile(LayerForest, tid) {
		t.Fatal("loaded handle reports no data")
	}
	first := w.Reader()

	// A rebuild replaces the file; Reload keeps the reader and re-maps.
	writeForest(t, dir, 4)
	if _, err := w.Reload(); err != nil {
		t.Fatal(err)
	}
	if w.Reader() != first {
		t.Fatal("Reload replaced an existing reader")
	}
	if v, _ := w.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5); v != 4 {
		t.Fatalf("after rebuild: %d", v)
	}

	// Directory removed: unloaded again.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := w.Reload(); loaded || w.Loaded() {
		t.Fatal("still loaded after the directory was removed")
	}
}

// Reload next to concurrent lookups (run with -race).
func TestReloadableConcurrentReload(t *testing.T) {
	dir := t.TempDir()
	writeForest(t, dir, 5)
	writeLayerValue(t, dir, LayerProtected, 3)
	w := NewReloadable(dir, 4)
	w.Reader().retireDelay = 10 * time.Millisecond
	defer w.Close()
	ctx := context.Background()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 300 {
				v, err := w.SamplePointByLayer(ctx, LayerForest, 47.5, 8.5)
				if err != nil && !strings.Contains(err.Error(), "not loaded") {
					t.Error(err)
					return
				}
				if err == nil && v != 5 {
					t.Errorf("sample = %d", v)
					return
				}
				// A reload between two points of a track gives a value
				// or says that nothing is loaded, never another answer.
				class, err := w.ValueAt(LayerProtected, 47.5, 8.5)
				if err != nil && !errors.Is(err, ErrNotLoaded) {
					t.Error(err)
					return
				}
				if err == nil && class != 3 {
					t.Errorf("protection class = %d", class)
					return
				}
				w.SampleWay(orb.LineString{{8.5, 47.5}, {8.6, 47.6}})
			}
		})
	}
	wg.Go(func() {
		for range 100 {
			if _, err := w.Reload(); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
	time.Sleep(50 * time.Millisecond) // let retired mappings unmap under -race
}

func TestBuildLayersAndCompleteness(t *testing.T) {
	if got := len(buildLayers("")); got != len(allVisLayers)+len(internalTrafficLayers) {
		t.Fatalf("all layers = %d", got)
	}
	if got := buildLayers("traffic"); len(got) != 5 {
		t.Fatalf("traffic layers = %v", got)
	}
	if got := buildLayers(LayerForest); len(got) != 1 || got[0] != LayerForest {
		t.Fatalf("forest layers = %v", got)
	}

	dir := t.TempDir()
	tid := graphpkg.TileIDFromCoord(47.5, 8.5)
	layers := []string{LayerForest, LayerNoise}
	since := time.Now().Add(-time.Minute)

	writeForest(t, dir, 1)
	if tileCompleteSince(dir, layers, tid, since) {
		t.Fatal("complete with a layer missing")
	}
	g := NewGrid(testCore, 500)
	noisePath := filepath.Join(dir, LayerNoise, "47_8.bin")
	if err := WriteFCOV(noisePath, fcovHeaderFromGrid(g), g.Data); err != nil {
		t.Fatal(err)
	}
	if !tileCompleteSince(dir, layers, tid, since) {
		t.Fatal("not complete with all layers new")
	}
	old := since.Add(-time.Hour)
	if err := os.Chtimes(noisePath, old, old); err != nil {
		t.Fatal(err)
	}
	if tileCompleteSince(dir, layers, tid, since) {
		t.Fatal("complete with a layer older than the build start")
	}
}

// A continued build keeps tiles written after the start of the stopped one.
// SingleTile mode with every layer present: no database access happens.
func TestRunBuildCoverageKeepsNewerTiles(t *testing.T) {
	dir := t.TempDir()
	start := time.Now().Add(-time.Minute)
	g := NewGrid(testCore, 500)
	for _, l := range buildLayers("") {
		if err := WriteFCOV(filepath.Join(dir, l, "47_8.bin"), fcovHeaderFromGrid(g), g.Data); err != nil {
			t.Fatal(err)
		}
	}
	var progress []int64
	err := RunBuildCoverage(context.Background(), nil, BuildCoverageOptions{
		BaseDir: dir, SingleTile: true, TileLat: 47, TileLon: 8, KeepNewerThan: start,
	}, func(cur, _ int64) { progress = append(progress, cur) })
	if err != nil {
		t.Fatalf("RunBuildCoverage: %v", err)
	}
	if len(progress) != 2 || progress[1] != 1 {
		t.Fatalf("progress = %v", progress)
	}
	if _, err := ReadBuildTimestamp(dir); err != nil {
		t.Fatalf("build timestamp not written: %v", err)
	}
}

func TestCoverageBBoxClause(t *testing.T) {
	if c := coverageBBoxClause(BuildCoverageOptions{}); c != "" {
		t.Fatalf("no bbox: %q", c)
	}
	// RegionBBox without Region is ignored (legacy behaviour).
	if c := coverageBBoxClause(BuildCoverageOptions{RegionBBox: [4]float64{1, 2, 3, 4}}); c != "" {
		t.Fatalf("region bbox without region: %q", c)
	}
	bb := [4]float64{46.5, 7.25, 47.75, 9.5}
	c := coverageBBoxClause(BuildCoverageOptions{BBox: &bb, RegionBBox: [4]float64{1, 2, 3, 4}, Region: "x"})
	if !strings.Contains(c, "ST_MakeEnvelope(7.250000, 46.500000, 9.500000, 47.750000, 4326)") {
		t.Fatalf("bbox clause = %q", c)
	}
}
