package graph

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/dem"
)

// TileBuildResult holds the outcome of building a single tile graph.
type TileBuildResult struct {
	TileID    uint32
	NodeCount uint32
	EdgeCount uint32
	FilePath  string
	Duration  time.Duration
}

// BuildTile constructs and serializes the graph for a single 1x1-degree tile.
// The tile is built with an expanded bounding box (BorderBuffer) to ensure
// border nodes overlap with neighboring tiles for cross-tile routing.
// A per-tile dem.Reader is created from hgtDirs and closed after use.
// If coverageReader is non-nil, enrichment values are sampled from grids
// instead of SQL columns (Phase 2 CoverageReader integration).
func BuildTile(ctx context.Context, pool *pgxpool.Pool, tileID uint32,
	outputDir string, hgtDirs []string,
	coverageReader CoverageReader,
	progressFn func(step string, pct int)) (*TileBuildResult, error) {

	start := time.Now()
	tilePath := TileFilePath(outputDir, tileID)
	bbox := TileBBoxExpanded(tileID, BorderBuffer)

	// Without readable coverage grids the ways would get no weights for
	// forest, water, noise and traffic, and the tile would count as current.
	if coverageReader != nil {
		if err := coverageReader.PreloadTile(ctx, tileID); err != nil {
			return nil, fmt.Errorf("coverage for tile %d: %w", tileID, err)
		}
	}

	// Create DEM reader for this tile's bounding box.
	var demReader dem.Reader
	if len(hgtDirs) > 0 {
		var err error
		demReader, err = dem.NewReaderForTile(hgtDirs, tileID)
		if err != nil {
			return nil, fmt.Errorf("DEM reader for tile %d: %w", tileID, err)
		}
		defer demReader.Close()
	}

	g, err := Build(ctx, pool, "", &bbox, demReader, coverageReader, progressFn)
	if err != nil {
		return nil, fmt.Errorf("build tile %d: %w", tileID, err)
	}

	// borderDist must equal BorderBuffer so that every node in the overlap zone
	// between adjacent tiles is marked as a border node. A smaller value would
	// leave nodes in the 500m-2.2km band unmarked, breaking cross-tile matching.
	const borderDist = BorderBuffer
	borderIDs := IdentifyBorderNodes(tileID, g.NodeLat, g.NodeLon, borderDist)
	borderIdx := BuildBorderNodeIndex(borderIDs, g.NodeLat, g.NodeLon)

	g.IsBorder = make([]bool, g.NodeCount)
	for _, id := range borderIDs {
		g.IsBorder[id] = true
	}

	g.TileID = tileID
	g.BorderIndex = borderIdx

	// Build HGT manifest if hgtDirs were supplied. Best-effort: a manifest
	// failure only produces a warning — it must not abort a successful tile build.
	if len(hgtDirs) > 0 {
		manifest, manifestErr := buildHGTManifest(tileID, hgtDirs)
		if manifestErr != nil {
			slog.Warn("hgt manifest build failed, tile will have no drift detection",
				"tile_id", tileID, "error", manifestErr)
		} else {
			g.HGTManifest = manifest
		}
	}

	if err := Serialize(g, tilePath); err != nil {
		return nil, fmt.Errorf("serialize tile %d: %w", tileID, err)
	}

	slog.Info("tile built",
		"tile_id", tileID,
		"nodes", g.NodeCount,
		"edges", g.EdgeCount,
		"border_nodes", len(borderIDs),
		"path", tilePath,
		"duration", time.Since(start),
	)

	return &TileBuildResult{
		TileID:    tileID,
		NodeCount: g.NodeCount,
		EdgeCount: g.EdgeCount,
		FilePath:  tilePath,
		Duration:  time.Since(start),
	}, nil
}

// DiscoverTileIDs queries the database for all 1x1-degree tiles that contain
// routing-eligible OSM ways. Returns tile IDs sorted ascending.
func DiscoverTileIDs(ctx context.Context, pool *pgxpool.Pool) ([]uint32, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT
			CAST((lat + 90) * 360 + (lon + 180) AS INTEGER) AS tile_id
		FROM osm_ways,
		     generate_series(FLOOR(ST_YMin(geom))::int, FLOOR(ST_YMax(geom))::int) AS lat,
		     generate_series(FLOOR(ST_XMin(geom))::int, FLOOR(ST_XMax(geom))::int) AS lon
		WHERE highway IS NOT NULL AND highway != 'construction'
		  AND (tags->>'area') IS DISTINCT FROM 'yes'
		ORDER BY tile_id`)
	if err != nil {
		return nil, fmt.Errorf("discover tiles: %w", err)
	}
	defer rows.Close()

	var ids []uint32
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan tile id: %w", err)
		}
		ids = append(ids, uint32(id))
	}
	return ids, rows.Err()
}

// TileBuildOptions configures BuildAllTilesOpts.
type TileBuildOptions struct {
	// Workers is the degree of parallelism (<= 0: default).
	Workers int
	// FilterBBox [minLon, minLat, maxLon, maxLat] limits the build to tiles
	// touching it (inclusive); zero = all tiles.
	FilterBBox [4]float64
	// Cells, when non-nil, limits the build to exactly these tiles (tile
	// ids); a listed tile without OSM data is not built. Applied together
	// with FilterBBox when both are set.
	Cells []uint32
	// Skipped, when set, is called once before the build with the tiles of
	// Cells that have no OSM data and are therefore not built. A file of such
	// a tile from an earlier build is not touched here; the caller decides.
	Skipped func(tileIDs []uint32)
	// Force rebuilds existing tiles. The old file stays in place until the
	// new one replaces it by rename, so a stopped build keeps it.
	Force bool
	// KeepNewerThan skips a tile whose file was written at or after this time,
	// also with Force (a stopped build that is continued). Zero = off.
	KeepNewerThan time.Time
	// Progress is called per tile step. May be nil.
	Progress func(tileID uint32, step string, pct int)
}

// AbsentCells returns the ids of cells that are not in discovered, in the
// order of cells, without duplicates.
func AbsentCells(discovered, cells []uint32) []uint32 {
	have := make(map[uint32]bool, len(discovered))
	for _, id := range discovered {
		have[id] = true
	}
	var out []uint32
	for _, id := range cells {
		if !have[id] {
			have[id] = true // report each id once
			out = append(out, id)
		}
	}
	return out
}

// keepExistingTile decides whether the existing file of a tile stays.
func keepExistingTile(info os.FileInfo, opts TileBuildOptions) bool {
	if info.Size() == 0 {
		return false
	}
	if !opts.KeepNewerThan.IsZero() && !info.ModTime().Before(opts.KeepNewerThan) {
		return true
	}
	return !opts.Force
}

// selectTiles returns the discovered tiles the options ask for: those
// touching FilterBBox (when set) and listed in Cells (when non-nil).
func selectTiles(ids []uint32, opts TileBuildOptions) []uint32 {
	var want map[uint32]bool
	if opts.Cells != nil {
		want = make(map[uint32]bool, len(opts.Cells))
		for _, id := range opts.Cells {
			want[id] = true
		}
	}
	// FilterBBox uses [minLon, minLat, maxLon, maxLat] (geographic order);
	// TileBBox returns [latMin, lonMin, latMax, lonMax].
	minLon, minLat, maxLon, maxLat := opts.FilterBBox[0], opts.FilterBBox[1], opts.FilterBBox[2], opts.FilterBBox[3]
	useBBox := opts.FilterBBox != [4]float64{}
	out := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if want != nil && !want[id] {
			continue
		}
		if useBBox {
			tb := TileBBox(id)
			if tb[3] < minLon || tb[1] > maxLon || tb[2] < minLat || tb[0] > maxLat {
				continue
			}
		}
		out = append(out, id)
	}
	return out
}

// BuildAllTilesOpts discovers all tiles with OSM data and builds them in
// parallel using errgroup. Already-existing tile files are skipped unless
// opts.Force is set. Memory is freed after each tile via GC + FreeOSMemory to
// stay within RAM limits.
//
// If opts.Workers <= 0, it defaults to min(max(NumCPU/4, 1), 4).
// If coverageReader is non-nil, enrichment values are sampled from grids
// instead of SQL columns.
func BuildAllTilesOpts(ctx context.Context, pool *pgxpool.Pool, outputDir string,
	hgtDirs []string, coverageReader CoverageReader, opts TileBuildOptions) ([]TileBuildResult, error) {
	workers, progressFn := opts.Workers, opts.Progress

	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", outputDir, err)
	}

	// Warn if route membership has not been enriched
	var nullCount int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM osm_ways WHERE highway IS NOT NULL AND is_cycleroute IS NULL`).Scan(&nullCount); err == nil && nullCount > 1000 {
		slog.Warn("tile build: route membership not enriched for most ways",
			"null_count", nullCount,
			"hint", "Run 'Route-Membership' from Settings before building tiles for cycleroute/hikeroute boost")
	}

	tileIDs, err := DiscoverTileIDs(ctx, pool)
	if err != nil {
		return nil, err
	}
	slog.Info("discovered tiles", "count", len(tileIDs))

	total := len(tileIDs)
	if opts.Skipped != nil && opts.Cells != nil {
		opts.Skipped(AbsentCells(tileIDs, opts.Cells))
	}
	tileIDs = selectTiles(tileIDs, opts)
	if len(tileIDs) != total {
		slog.Info("tile build: filtered", "total", total, "filtered", len(tileIDs))
	}

	// Report total tile count for progress tracking.
	if progressFn != nil {
		progressFn(0, "discovering", len(tileIDs))
	}

	// Default worker count: up to 4 parallel tile builds.
	// Each tile needs ~3 DB connections (COUNT removed → 2 now) and ~2-4 GB RAM.
	if workers <= 0 {
		workers = min(max(runtime.NumCPU()/4, 1), 4)
	}
	slog.Info("tile build parallelism", "workers", workers)

	var mu sync.Mutex
	var results []TileBuildResult

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(workers)

	for i, tileID := range tileIDs {
		tilePath := TileFilePath(outputDir, tileID)

		// The writer replaces a tile by rename: an existing file is never
		// deleted before its rebuild, so routing keeps the old tile until the
		// new one is complete, and a stopped build leaves it in place.
		if info, err := os.Stat(tilePath); err == nil && keepExistingTile(info, opts) {
			slog.Info("tile already exists, skipping", "tile_id", tileID, "path", tilePath)
			if progressFn != nil {
				progressFn(tileID, fmt.Sprintf("tile %d/%d", i+1, len(tileIDs)), 100)
			}
			continue
		}

		g.Go(func() error {
			slog.Info("building tile", "tile_id", tileID, "index", i+1, "total", len(tileIDs))
			result, err := BuildTile(gCtx, pool, tileID, outputDir, hgtDirs, coverageReader,
				func(step string, pct int) {
					if progressFn != nil {
						progressFn(tileID, fmt.Sprintf("tile %d/%d", i+1, len(tileIDs)), pct)
					}
				})
			if err != nil {
				return fmt.Errorf("tile %d: %w", tileID, err)
			}

			mu.Lock()
			results = append(results, *result)
			mu.Unlock()

			runtime.GC()
			debug.FreeOSMemory()
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return results, err
	}

	return results, nil
}

// buildHGTManifest enumerates the HGT cells needed for tileID, locates each
// file in hgtDirs (highest-resolution-first), acquires a shared flock, stats
// the file, hashes its content with xxhash3, and performs a post-read
// mtime+size re-check to detect HGT rotation during the build.
//
// Returns an error only if a rotation is detected (inconsistent pre/post stat).
// Missing cells are silently omitted — partial coverage is normal.
//
// Linux-only: flock(2) is advisory and ineffective on NFS without -o nolock.
// Documented limitation: operations on NFS-mounted HGT stores may not be
// protected; use local storage for production deployments.
func buildHGTManifest(tileID uint32, hgtDirs []string) (*HGTManifest, error) {
	bbox := TileBBoxExpanded(tileID, BorderBuffer)
	cells := dem.HGTCellsForBBox(bbox)

	var refs []HGTCellRef
	for _, cell := range cells {
		filename := cell.FileName()
		var found bool
		for _, dir := range hgtDirs {
			path := dir + "/" + filename

			f, err := os.Open(path)
			if err != nil {
				continue
			}

			// Shared flock — allows concurrent tile builds to coexist.
			// Blocks writers that hold an exclusive lock.
			if lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); lockErr != nil {
				f.Close()
				slog.Warn("hgt manifest: flock failed", "path", path, "error", lockErr)
				continue
			}

			// Pre-read stat.
			info, err := f.Stat()
			if err != nil {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck
				f.Close()
				slog.Warn("hgt manifest: stat failed", "path", path, "error", err)
				continue
			}
			preSize := info.Size()
			preMtime := info.ModTime()

			// Hash the first and last 64 KB of the file (partial drift-detection
			// heuristic — see dem.Xxh3Partial for rationale). Must use the same
			// algorithm as drift_scan.go so that manifest hashes match at scan time.
			// Release the shared lock and close the fd before Xxh3Partial reopens
			// the file; the post-read stat below detects any rotation that occurs
			// in the window between lock release and hash completion.
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck
			f.Close()

			digest, err := dem.Xxh3Partial(path)
			if err != nil {
				slog.Warn("hgt manifest: hash read failed", "path", path, "error", err)
				continue
			}

			// Post-read re-check: detect HGT rotation during the read.
			info2, err := os.Stat(path)
			if err != nil {
				slog.Warn("hgt manifest: post-read stat failed", "path", path, "error", err)
				continue
			}
			if info2.Size() != preSize || info2.ModTime() != preMtime {
				return nil, fmt.Errorf("hgt manifest: HGT rotated during tile build (%s): pre size=%d mtime=%v, post size=%d mtime=%v",
					path, preSize, preMtime, info2.Size(), info2.ModTime())
			}

			// Strip ".hgt" extension for the cell name stored in the manifest.
			cellName := filename[:len(filename)-4]
			refs = append(refs, HGTCellRef{
				CellName: cellName,
				FileSize: preSize,
				Xxhash3:  digest,
			})
			found = true
			break
		}
		if !found {
			// Missing cell is normal for tiles with partial DEM coverage.
			slog.Debug("hgt manifest: no file for cell", "cell", filename)
		}
	}

	return &HGTManifest{Cells: refs}, nil
}
