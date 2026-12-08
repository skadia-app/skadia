package routing

import (
	"context"
	"testing"
)

func cacheBudget(m *GraphManager) int64 {
	_, _, _, _, b := m.CacheStats()
	return b
}

// The landmark preprocessing runs with a small tile cache; the budget is
// restored after it, also after a failure, unless it was changed meanwhile.
func TestShrinkTileCacheDuringLandmarks(t *testing.T) {
	const budget = int64(4_000_000_000)
	m := &GraphManager{}
	m.tiledReader.Store(NewTiledGraphReader(t.TempDir(), budget))

	restore := m.shrinkTileCache(landmarkCacheBytes)
	if got := cacheBudget(m); got != landmarkCacheBytes {
		t.Fatalf("budget while shrunk = %d", got)
	}
	restore()
	if got := cacheBudget(m); got != budget {
		t.Fatalf("budget after restore = %d", got)
	}

	// An admin's change in between wins.
	restore = m.shrinkTileCache(landmarkCacheBytes)
	m.SetCacheBudget(1_000_000_000)
	restore()
	if got := cacheBudget(m); got != 1_000_000_000 {
		t.Fatalf("budget after a change in between = %d", got)
	}

	// A budget already below the landmark budget stays as it is.
	m.SetCacheBudget(100 << 20)
	m.shrinkTileCache(landmarkCacheBytes)()
	if got := cacheBudget(m); got != 100<<20 {
		t.Fatalf("small budget = %d", got)
	}

	// RebuildLandmarks restores the budget after a failed preprocessing
	// (no tiles here).
	m.SetCacheBudget(budget)
	if _, err := m.RebuildLandmarks(context.Background(), nil, LandmarkOptions{TileDir: t.TempDir(), CacheBytes: budget}); err == nil {
		t.Fatal("no error without tiles")
	}
	if got := cacheBudget(m); got != budget {
		t.Fatalf("budget after RebuildLandmarks = %d", got)
	}

	// Without a reader nothing happens.
	(&GraphManager{}).shrinkTileCache(landmarkCacheBytes)()
}
