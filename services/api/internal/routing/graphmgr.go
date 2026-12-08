package routing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// nullCoverageAdapter returns zero coverage values when no FCOV files exist.
type nullCoverageAdapter struct{}

func (a *nullCoverageAdapter) PreloadTile(ctx context.Context, tileID uint32) error {
	return nil
}

func (a *nullCoverageAdapter) SampleWay(geom orb.LineString) graph.CoverageData {
	return graph.CoverageData{}
}

// coverageAdapter wraps coverage.CoverageReader to satisfy graph.CoverageReader.
// Needed to avoid import cycles: coverage imports graph, so graph cannot import coverage.
type coverageAdapter struct {
	reader coverage.CoverageReader
}

func (a *coverageAdapter) PreloadTile(ctx context.Context, tileID uint32) error {
	return a.reader.PreloadTile(ctx, tileID)
}

func (a *coverageAdapter) SampleWay(geom orb.LineString) graph.CoverageData {
	cr := a.reader.SampleWay(geom)
	return graph.CoverageData{
		ForestPct:         cr.ForestPct,
		ProtectedArea:     cr.ProtectedArea,
		LanduseClass:      cr.LanduseClass,
		NoiseScore:        cr.NoiseScore,
		Urbanization:      cr.Urbanization,
		RiverProximity:    cr.RiverProximity,
		Water:             cr.Water,
		TrafficPopulate:   cr.TrafficPopulate,
		TrafficIndustrial: cr.TrafficIndustrial,
		TrafficMWDensity:  cr.TrafficMWDensity,
		TrafficHWDensity:  cr.TrafficHWDensity,
	}
}

// ErrCoverageNotLoaded is returned by RebuildTilesOpts with RequireCoverage
// when no coverage grids are loaded: tiles built now would carry zero
// landscape weights.
var ErrCoverageNotLoaded = errors.New("routing: coverage grids not loaded")

// ErrRebuildInProgress is returned when another rebuild runs in this process.
var ErrRebuildInProgress = errors.New("rebuild already in progress")

// GraphManager manages the tiled routing graph.
// All routing goes through UnifiedRouter backed by TiledGraphReader.
//
// The tiled reader and the tile manager are swapped atomically: Reload may
// create them while requests read them.
type GraphManager struct {
	mu       sync.Mutex // serializes rebuilds
	routerMu sync.Mutex // guards unifiedRouter
	reloadMu sync.Mutex // serializes InitTiledReader and Reload

	// Tile management (for status display and rebuild rescan).
	tileMgr atomic.Pointer[TileManager]

	// Unified routing via GraphReader interface.
	tiledReader   atomic.Pointer[TiledGraphReader]
	unifiedRouter *UnifiedRouter

	// CoverageReader feeds landscape weights into tile builds. A reader with
	// a Loaded() bool method (coverage.Reloadable) counts as absent while it
	// is not loaded.
	CoverageReader coverage.CoverageReader

	// DEMSvc is injected at boot and forwarded to every UnifiedRouter instance
	// created by this manager. May be nil when DEM data is unavailable.
	DEMSvc dem.Servicer
}

// coverageLoaded reports whether CoverageReader can deliver weights.
func (m *GraphManager) coverageLoaded() bool {
	if m.CoverageReader == nil {
		return false
	}
	if l, ok := m.CoverageReader.(interface{ Loaded() bool }); ok {
		return l.Loaded()
	}
	return true
}

func routerConcurrency(m *GraphManager) (maxConcurrent, isoConcurrency int) {
	maxConcurrent = 8
	if os.Getenv("ROUTING_BIDIRECTIONAL") == "true" {
		maxConcurrent = m.MaxConcurrentRoutes()
	}
	isoConcurrency = 2
	if v := os.Getenv("SKADIA_ISO_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			isoConcurrency = n
		}
	}
	return maxConcurrent, isoConcurrency
}

// InitTiledReader initializes a TiledGraphReader and UnifiedRouter.
// Returns (true, nil) if tiles were found, (false, nil) if dir is absent/empty,
// or (false, err) on real errors.
func (m *GraphManager) InitTiledReader(tileDir string, cacheBytes int64) (bool, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	return m.initTiledReaderLocked(tileDir, cacheBytes)
}

func (m *GraphManager) initTiledReaderLocked(tileDir string, cacheBytes int64) (bool, error) {
	if _, err := os.Stat(tileDir); os.IsNotExist(err) {
		return false, nil
	}
	reader := NewTiledGraphReader(tileDir, cacheBytes)
	if !reader.HasTiles() {
		return false, nil
	}
	m.tiledReader.Store(reader)
	maxConcurrent, isoConcurrency := routerConcurrency(m)
	router := NewUnifiedRouter(reader, maxConcurrent, isoConcurrency, m.DEMSvc)
	m.routerMu.Lock()
	m.unifiedRouter = router
	m.routerMu.Unlock()

	// Initialize TileManager for status display (tile_count, tile_cached).
	mgr, err := NewTileManager(tileDir, cacheBytes)
	if err == nil && mgr.TileCount() > 0 {
		m.tileMgr.Store(mgr)
	}

	slog.Info("unified tiled reader initialized",
		"tile_dir", tileDir,
		"cache_bytes", cacheBytes,
	)
	return true, nil
}

// Reload makes this process serve the tiles on disk now: it creates the tiled
// reader when tiles appeared after startup, and otherwise rescans the tile
// index, flushes the tile cache and recreates the router lazily. Called after
// a tile build here and when another instance changed the tiles. Returns
// whether tiles are loaded.
func (m *GraphManager) Reload(tileDir string, cacheBytes int64) (bool, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()

	reader := m.tiledReader.Load()
	if reader == nil {
		return m.initTiledReaderLocked(tileDir, cacheBytes)
	}
	if tm := m.tileMgr.Load(); tm != nil {
		if err := tm.Rescan(); err != nil {
			return true, fmt.Errorf("rescan tiles: %w", err)
		}
	} else if mgr, err := NewTileManager(tileDir, cacheBytes); err == nil && mgr.TileCount() > 0 {
		m.tileMgr.Store(mgr)
	}
	// Flush the unified reader cache so rebuilt tiles are served fresh.
	reader.Flush()
	m.routerMu.Lock()
	m.unifiedRouter = nil // force lazy re-creation
	m.routerMu.Unlock()
	return true, nil
}

// UnifiedRouter returns the UnifiedRouter.
// Lazily recreates from tiledReader after a Flush/RebuildTilesOpts cycle.
// Returns nil if InitTiledReader has not been called or no tiles are available.
func (m *GraphManager) UnifiedRouter() *UnifiedRouter {
	m.routerMu.Lock()
	defer m.routerMu.Unlock()
	if m.unifiedRouter != nil {
		return m.unifiedRouter
	}
	// Lazy recreate: tiledReader is still valid after Flush, only the
	// unifiedRouter pointer was cleared to force recreation with fresh tiles.
	if reader := m.tiledReader.Load(); reader != nil {
		maxC, isoConcurrency := routerConcurrency(m)
		m.unifiedRouter = NewUnifiedRouter(reader, maxC, isoConcurrency, m.DEMSvc)
		slog.Info("unified router lazily recreated after tile rebuild")
	}
	return m.unifiedRouter
}

// TileManager returns the underlying TileManager, or nil if tile mode
// is not active. Used by the status handler for tile_count/tile_cached.
func (m *GraphManager) TileManager() *TileManager {
	return m.tileMgr.Load()
}

// Reader returns the GraphReader for surface enrichment (and other non-routing
// consumers that need tile-level graph access). Returns nil if no tiles loaded.
func (m *GraphManager) Reader() GraphReader {
	if r := m.tiledReader.Load(); r != nil {
		return r
	}
	return nil
}

// SetCacheBudget adjusts the tile cache budget at runtime.
func (m *GraphManager) SetCacheBudget(newBytes int64) {
	if r := m.tiledReader.Load(); r != nil {
		r.SetCacheBudget(newBytes)
	}
}

// CacheStats returns cache statistics.
func (m *GraphManager) CacheStats() (hits, misses, evictions, usedBytes, budgetBytes int64) {
	if r := m.tiledReader.Load(); r != nil {
		return r.CacheStats()
	}
	return 0, 0, 0, 0, 0
}

// MaxConcurrentRoutes returns the recommended concurrent route limit based on cache budget.
func (m *GraphManager) MaxConcurrentRoutes() int {
	r := m.tiledReader.Load()
	if r == nil {
		return 8
	}
	_, _, _, _, budget := r.CacheStats()
	if budget <= 1_500_000_000 {
		return 2
	}
	if budget <= 3_500_000_000 {
		return 3
	}
	return 4
}

// RebuildOptions configures RebuildTilesOpts.
type RebuildOptions struct {
	TileDir    string
	CacheBytes int64
	HGTDirs    []string
	Workers    int
	// FilterBBox [minLon, minLat, maxLon, maxLat]; zero = all tiles. The
	// filter is inclusive: it selects the tiles touching the box.
	FilterBBox [4]float64
	// Cells, when non-nil, limits the build to exactly these tiles
	// (graph.TileBuildOptions.Cells).
	Cells []uint32
	// Skipped receives the tiles of Cells without OSM data, which are not
	// built (graph.TileBuildOptions.Skipped).
	Skipped func(tileIDs []uint32)
	// SkipLandmarks leaves out the landmark preprocessing after the build
	// (the caller runs RebuildLandmarks once after all its builds).
	SkipLandmarks bool
	// Force rebuilds existing tiles (each replaced by rename when done).
	Force bool
	// KeepNewerThan keeps tiles written at or after this time, also with
	// Force (a continued build). Zero = off.
	KeepNewerThan time.Time
	// RequireCoverage refuses to build (ErrCoverageNotLoaded) when no
	// coverage grids are loaded, instead of building with zero weights.
	RequireCoverage bool
	Progress        func(tileID uint32, step string, pct int)
}

// RebuildTilesOpts builds the tiles, runs the landmark preprocessing over all
// tiles unless SkipLandmarks is set, and reloads this process's tile reader
// (creating it when these are the first tiles). Returns ErrRebuildInProgress
// when a rebuild runs. A landmark failure does not fail the build here; a
// caller that has to record it skips the landmarks and calls
// RebuildLandmarks.
func (m *GraphManager) RebuildTilesOpts(ctx context.Context, pool *pgxpool.Pool, opts RebuildOptions) error {
	if opts.RequireCoverage && !m.coverageLoaded() {
		return ErrCoverageNotLoaded
	}
	if !m.mu.TryLock() {
		return ErrRebuildInProgress
	}
	defer m.mu.Unlock()
	progressFn := opts.Progress

	// A07: Use DiskCoverageReader for coverage data (from build-coverage binaries).
	var adapter graph.CoverageReader
	if m.coverageLoaded() {
		adapter = &coverageAdapter{reader: m.CoverageReader}
	} else {
		slog.Warn("coverage reader not initialized: tile build will use zero coverage values. Run build-coverage for full enrichment.")
		adapter = &nullCoverageAdapter{}
	}

	results, err := graph.BuildAllTilesOpts(ctx, pool, opts.TileDir, opts.HGTDirs, adapter, graph.TileBuildOptions{
		Workers: opts.Workers, FilterBBox: opts.FilterBBox, Cells: opts.Cells, Skipped: opts.Skipped, Force: opts.Force,
		KeepNewerThan: opts.KeepNewerThan, Progress: progressFn,
	})
	if err != nil {
		return err
	}
	slog.Info("tile build complete", "tiles_built", len(results))

	if !opts.SkipLandmarks {
		// Best effort: the tiles are complete without landmark sections.
		if _, err := m.runLandmarks(ctx, pool, opts.TileDir, func(step string, _, _ int) {
			if progressFn != nil {
				progressFn(math.MaxUint32, fmt.Sprintf("landmarks: %s", step), 0)
			}
		}); err != nil {
			slog.Warn("landmark preprocessing failed (non-fatal)", "error", err)
		}
	}

	if _, err := m.Reload(opts.TileDir, opts.CacheBytes); err != nil {
		return fmt.Errorf("reload tiles after build: %w", err)
	}
	return nil
}

// LandmarkOptions configures RebuildLandmarks.
type LandmarkOptions struct {
	TileDir    string
	CacheBytes int64
	// Fresh removes the checkpoints a stopped earlier preprocessing left in
	// the tile directory before starting, so that none of its results is
	// reused (the tiles changed since).
	Fresh bool
	// Progress is called per preprocessing step. May be nil.
	Progress func(step string, current, total int)
}

// RebuildLandmarks runs the landmark preprocessing over all tiles of the
// directory and reloads this process's tile reader, also after a failure
// (the preprocessing rewrites the tile files as it goes). While it runs the
// tile reader cache is held at landmarkCacheBytes (shrinkTileCache). It
// returns the number of landmarks. Returns ErrRebuildInProgress while a
// tile build or another landmark run is active.
func (m *GraphManager) RebuildLandmarks(ctx context.Context, pool *pgxpool.Pool, opts LandmarkOptions) (int, error) {
	if !m.mu.TryLock() {
		return 0, ErrRebuildInProgress
	}
	defer m.mu.Unlock()
	if opts.Fresh {
		cleanupCheckpoints(opts.TileDir)
	}
	restore := m.shrinkTileCache(landmarkCacheBytes)
	n, err := m.runLandmarks(ctx, pool, opts.TileDir, opts.Progress)
	if _, rerr := m.Reload(opts.TileDir, opts.CacheBytes); rerr != nil {
		err = errors.Join(err, fmt.Errorf("reload tiles after landmarks: %w", rerr))
	}
	restore()
	return n, err
}

// landmarkCacheBytes is the tile reader cache budget while the landmark
// preprocessing runs. The preprocessing holds a graph over all tiles in
// memory (about 0.24 GiB per million nodes), next to a cache of up to
// several GiB in the same memory limit. Routing goes on meanwhile with a
// cache that fits the tiles of a few routes; a miss loads the tile from
// disk again.
const landmarkCacheBytes int64 = 512 << 20

// shrinkTileCache lowers the budget of the tile reader cache to at most
// budget and drops the cached tiles, so that their memory is free for the
// landmark preprocessing; requests keep being served and load tiles on a
// miss. The returned func sets the budget back, unless it was changed in
// between (an admin's cache setting wins) or the reader was replaced (a new
// reader starts with its own budget). Without a reader both do nothing.
func (m *GraphManager) shrinkTileCache(budget int64) (restore func()) {
	r := m.tiledReader.Load()
	if r == nil {
		return func() {}
	}
	_, _, _, _, prev := r.CacheStats()
	if prev <= budget {
		return func() {}
	}
	r.SetCacheBudget(budget)
	// The tiles are rewritten by the preprocessing and the cache is
	// flushed after it anyway; dropping them now frees their memory before
	// the preprocessing allocates its graph.
	r.Flush()
	slog.Info("tile cache reduced for the landmark preprocessing", "budget_bytes", budget, "previous_bytes", prev)
	return func() {
		if m.tiledReader.Load() != r {
			return
		}
		// Raising the budget evicts nothing: set it under the cache lock
		// only while it is still the one set here.
		c := r.cache
		c.mu.Lock()
		restored := c.maxBytes == budget
		if restored {
			c.maxBytes = prev
		}
		c.mu.Unlock()
		if restored {
			slog.Info("tile cache budget restored after the landmark preprocessing", "budget_bytes", prev)
		}
	}
}

// runLandmarks runs the unified landmark preprocessing; the caller holds mu.
func (m *GraphManager) runLandmarks(ctx context.Context, pool *pgxpool.Pool, tileDir string,
	progress func(step string, current, total int)) (int, error) {
	slog.Info("starting landmark preprocessing (unified CSR)")
	meta, err := RunUnifiedLandmarkPreprocessing(ctx, tileDir, pool, progress)
	if err != nil {
		// A failed or stopped preprocessing returns without closing its
		// graph over all tiles (several GiB). Return that memory to the
		// system now, as the successful path does, instead of at some later
		// collection: the next memory-heavy work of this process (such as
		// the segment builder, a child process in the same memory limit)
		// must not start next to it.
		debug.FreeOSMemory()
		return 0, fmt.Errorf("landmark preprocessing: %w", err)
	}
	n := 0
	if meta != nil {
		n = int(meta.LandmarkCount)
	}
	slog.Info("landmark preprocessing complete", "landmarks", n)
	return n, nil
}
