package coverage

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

// BuildCoverageOptions configures the build-coverage command.
type BuildCoverageOptions struct {
	BaseDir    string
	Layer      string
	Region     string     // region name (e.g. austria, germany, switzerland) — informational only
	RegionBBox [4]float64 // [minLat, minLon, maxLat, maxLon]; used only when Region != ""
	// BBox [minLat, minLon, maxLat, maxLon] restricts the build to tiles with
	// data inside it, without a Region name. Takes precedence over RegionBBox.
	BBox       *[4]float64
	TileLat    int
	TileLon    int
	SingleTile bool
	// Cells, when non-nil, limits the build to exactly these tiles (tile
	// ids) among those discovered; a listed tile without data is not built.
	// Ignored with SingleTile.
	Cells []uint32
	// Skipped, when set, is called once before the build with the tiles of
	// Cells that have no data and are therefore not built. A file of such a
	// tile from an earlier build is not touched here; the caller decides.
	Skipped func(tileIDs []uint32)
	Workers int
	// KeepNewerThan skips a tile whose files of every layer this build writes
	// exist and were written at or after this time (a build that was stopped
	// and is continued). Zero = build every tile.
	KeepNewerThan time.Time
}

// buildLayers returns the layer directories a build with filterLayer writes.
func buildLayers(filterLayer string) []string {
	var out []string
	for _, l := range allVisLayers {
		if shouldWriteLayer(l, filterLayer) {
			out = append(out, l)
		}
	}
	for _, l := range internalTrafficLayers {
		if shouldWriteLayer(l, filterLayer) {
			out = append(out, l)
		}
	}
	return out
}

// tileCompleteSince reports whether every layer file of tileID exists and was
// modified at or after since.
func tileCompleteSince(baseDir string, layers []string, tileID uint32, since time.Time) bool {
	fname := tileFilename(tileBBoxToBound(graphpkg.TileBBox(tileID)))
	for _, l := range layers {
		info, err := os.Stat(filepath.Join(baseDir, l, fname))
		if err != nil || info.ModTime().Before(since) {
			return false
		}
	}
	return true
}

// onlyCells returns the ids listed in cells; all ids when cells is nil.
func onlyCells(ids, cells []uint32) []uint32 {
	if cells == nil {
		return ids
	}
	want := make(map[uint32]bool, len(cells))
	for _, id := range cells {
		want[id] = true
	}
	out := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if want[id] {
			out = append(out, id)
		}
	}
	return out
}

// RunBuildCoverage builds coverage binary files for all (or filtered) tiles.
// If opts.Region is non-empty, opts.RegionBBox must be set to the region bounding box
// [minLat, minLon, maxLat, maxLon] by the caller (to avoid import cycles).
func RunBuildCoverage(ctx context.Context, pool *pgxpool.Pool, opts BuildCoverageOptions,
	progressFn func(current, total int64)) error {

	if opts.Workers <= 0 {
		opts.Workers = 4
	}

	var tileIDs []uint32
	if opts.SingleTile {
		tileIDs = []uint32{graphpkg.TileIDFromCoord(float64(opts.TileLat)+0.5, float64(opts.TileLon)+0.5)}
	} else {
		var err error
		tileIDs, err = discoverCoverageTiles(ctx, pool, coverageBBoxClause(opts))
		if err != nil {
			return fmt.Errorf("discover tiles: %w", err)
		}
		if opts.Skipped != nil && opts.Cells != nil {
			opts.Skipped(graphpkg.AbsentCells(tileIDs, opts.Cells))
		}
		tileIDs = onlyCells(tileIDs, opts.Cells)
	}

	total := int64(len(tileIDs))
	if progressFn != nil {
		progressFn(0, total)
	}
	slog.Info("build-coverage: discovered tiles", "count", total)

	noiseCfg := DefaultNoiseSettings()
	layers := buildLayers(opts.Layer)
	var done, kept atomic.Int64
	var firstErr atomic.Value // stores first error for logging

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(opts.Workers)

	for _, tid := range tileIDs {
		g.Go(func() error {
			if !opts.KeepNewerThan.IsZero() && tileCompleteSince(opts.BaseDir, layers, tid, opts.KeepNewerThan) {
				kept.Add(1)
				n := done.Add(1)
				if progressFn != nil {
					progressFn(n, total)
				}
				return nil
			}
			tg, ti, err := buildGridsForTile(gctx, pool, tid, noiseCfg)
			if err != nil {
				if firstErr.CompareAndSwap(nil, err) {
					slog.Error("build-coverage: tile failed", "tileID", tid, "error", err)
				}
				return err
			}
			defer tg.Release()
			// Never write a tile whose build may have been cut short by a
			// stop: a continued build keeps tiles written after it began.
			if err := gctx.Err(); err != nil {
				if ti != nil {
					ti.release()
				}
				return err
			}

			bbox := graphpkg.TileBBox(tid)
			core := tileBBoxToBound(bbox)

			err = WriteTileGrids(tg, ti, opts.BaseDir, core, opts.Layer)
			if ti != nil {
				ti.release()
			}
			if err != nil {
				return err
			}

			n := done.Add(1)
			if progressFn != nil {
				progressFn(n, total)
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := WriteBuildTimestamp(opts.BaseDir); err != nil {
		return fmt.Errorf("write timestamp: %w", err)
	}

	slog.Info("build-coverage: complete", "tiles", total, "kept", kept.Load())
	return nil
}

// coverageBBoxClause returns the SQL filter of opts: BBox, else RegionBBox
// when a Region is named, else none.
func coverageBBoxClause(opts BuildCoverageOptions) string {
	if opts.BBox == nil && opts.Region == "" {
		return ""
	}
	bbox := opts.RegionBBox
	if opts.BBox != nil {
		bbox = *opts.BBox
	}
	return fmt.Sprintf(
		" AND ST_Intersects(geom, ST_MakeEnvelope(%f, %f, %f, %f, 4326))",
		bbox[1], bbox[0], bbox[3], bbox[2])
}

// discoverCoverageTiles finds all 1°×1° tiles that have ANY OSM data relevant
// for coverage grids. Unlike discoverActiveTiles (which only checks osm_ways),
// this queries all tables used by the coverage builder: forests, waters,
// waterways, landuse, boundaries, pois, railways, and ways.
func discoverCoverageTiles(ctx context.Context, pool *pgxpool.Pool, bboxClause string) ([]uint32, error) {
	type tableSpec struct {
		table string
		where string // extra WHERE conditions (appended with AND)
	}
	tables := []tableSpec{
		{"osm_ways", "highway IS NOT NULL"},
		{"osm_forests", ""},
		{"osm_waters", ""},
		{"osm_waterways", ""},
		{"osm_landuse", ""},
		{"osm_boundaries", ""},
		{"osm_pois", ""},
		{"osm_railways", ""},
	}

	var unions []string
	for _, t := range tables {
		extra := ""
		if t.where != "" {
			extra = " AND " + t.where
		}
		where := "WHERE geom IS NOT NULL" + extra + bboxClause
		// Centroid — covers point/polygon features
		unions = append(unions, fmt.Sprintf(
			"SELECT DISTINCT %s AS tid FROM %s %s",
			tileExprPoint("ST_PointOnSurface(geom)"), t.table, where))
		// SW corner of bounding box — catches start of linear features
		unions = append(unions, fmt.Sprintf(
			"SELECT DISTINCT %s AS tid FROM %s %s",
			tileExprPoint("ST_MakePoint(ST_XMin(geom), ST_YMin(geom))"), t.table, where))
		// NE corner of bounding box — catches end of linear features
		unions = append(unions, fmt.Sprintf(
			"SELECT DISTINCT %s AS tid FROM %s %s",
			tileExprPoint("ST_MakePoint(ST_XMax(geom), ST_YMax(geom))"), t.table, where))
	}

	q := "SELECT DISTINCT tid FROM (" + joinSQL(unions) + ") sub"
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tiles []uint32
	for rows.Next() {
		var tid int
		if err := rows.Scan(&tid); err != nil {
			return nil, err
		}
		tiles = append(tiles, uint32(tid))
	}
	return tiles, rows.Err()
}

func joinSQL(parts []string) string {
	var result strings.Builder
	result.WriteString(parts[0])
	for _, p := range parts[1:] {
		result.WriteString(" UNION ALL " + p)
	}
	return result.String()
}

// tileExprPoint builds the SQL expression that converts a point expression
// into a 1°×1° tile ID using the formula (floor(lat)+90)*360 + (floor(lon)+180).
func tileExprPoint(pointExpr string) string {
	return fmt.Sprintf("((floor(ST_Y(%s))::int + 90) * 360 + (floor(ST_X(%s))::int + 180))::int",
		pointExpr, pointExpr)
}
