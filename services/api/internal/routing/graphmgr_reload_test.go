package routing

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Tiles that appear after startup are served after Reload, without a restart.
func TestGraphManagerReloadCreatesReader(t *testing.T) {
	dir := t.TempDir()
	m := &GraphManager{}
	if ok, err := m.InitTiledReader(dir, 100_000_000); ok || err != nil {
		t.Fatalf("init on empty dir: %v %v", ok, err)
	}
	if m.Reader() != nil || m.UnifiedRouter() != nil || m.TileManager() != nil {
		t.Fatal("routing available without tiles")
	}

	writeDummyTile(t, dir, graph.TileIDFromCoord(47.37, 8.54))
	ok, err := m.Reload(dir, 100_000_000)
	if err != nil || !ok {
		t.Fatalf("Reload = %v, %v", ok, err)
	}
	if m.Reader() == nil || m.UnifiedRouter() == nil {
		t.Fatal("no reader or router after Reload")
	}
	if tm := m.TileManager(); tm == nil || tm.TileCount() != 1 {
		t.Fatalf("tile manager = %v", tm)
	}

	// A second tile: Reload rescans and recreates the router.
	first := m.UnifiedRouter()
	writeDummyTile(t, dir, graph.TileIDFromCoord(46.37, 8.54))
	if ok, err := m.Reload(dir, 100_000_000); err != nil || !ok {
		t.Fatalf("second Reload = %v, %v", ok, err)
	}
	if m.TileManager().TileCount() != 2 {
		t.Fatalf("tile count = %d, want 2", m.TileManager().TileCount())
	}
	if m.UnifiedRouter() == first {
		t.Fatal("router not recreated after Reload")
	}
}

// Reload next to concurrent readers (run with -race): the reader, router
// and tile manager pointers are swapped safely.
func TestGraphManagerReloadConcurrent(t *testing.T) {
	dir := t.TempDir()
	m := &GraphManager{}
	writeDummyTile(t, dir, graph.TileIDFromCoord(47.37, 8.54))

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 200 {
				_ = m.Reader()
				_ = m.UnifiedRouter()
				_ = m.TileManager()
				// CacheStats is left out: it reads the cache's byte counter
				// without a lock by design (approximate snapshot).
			}
		})
	}
	wg.Go(func() {
		for range 50 {
			if _, err := m.Reload(dir, 100_000_000); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
}

type loadedFlagReader struct{ loaded bool }

func (r *loadedFlagReader) SampleWay(orb.LineString) coverage.CoverageResult {
	return coverage.CoverageResult{}
}
func (r *loadedFlagReader) PreloadTile(context.Context, uint32) error { return nil }
func (r *loadedFlagReader) Loaded() bool                              { return r.loaded }

func TestRebuildTilesRequireCoverage(t *testing.T) {
	m := &GraphManager{}
	opts := RebuildOptions{TileDir: t.TempDir(), RequireCoverage: true}
	if err := m.RebuildTilesOpts(context.Background(), nil, opts); !errors.Is(err, ErrCoverageNotLoaded) {
		t.Fatalf("no reader: err = %v", err)
	}
	m.CoverageReader = &loadedFlagReader{loaded: false}
	if err := m.RebuildTilesOpts(context.Background(), nil, opts); !errors.Is(err, ErrCoverageNotLoaded) {
		t.Fatalf("unloaded reader: err = %v", err)
	}
	m.CoverageReader = &loadedFlagReader{loaded: true}
	if !m.coverageLoaded() {
		t.Fatal("loaded reader not recognised")
	}
	// An unloaded handle on a missing directory counts as absent.
	m.CoverageReader = coverage.NewReloadable(t.TempDir()+"/absent", 4)
	if m.coverageLoaded() {
		t.Fatal("unloaded coverage handle counted as loaded")
	}
}

func TestRebuildTilesInProgress(t *testing.T) {
	m := &GraphManager{}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.RebuildTilesOpts(context.Background(), nil, RebuildOptions{TileDir: t.TempDir()}); !errors.Is(err, ErrRebuildInProgress) {
		t.Fatalf("err = %v", err)
	}
}
