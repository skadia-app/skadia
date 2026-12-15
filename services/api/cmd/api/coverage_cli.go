package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// Usage: api build-coverage [--layer=noise] [--region=austria] [--tile=47,8] [--workers=4]
func runBuildCoverageCLI(args []string) int {
	fs := flag.NewFlagSet("build-coverage", flag.ContinueOnError)
	layer := fs.String("layer", "", "Build only this layer")
	tile := fs.String("tile", "", "Build only this tile (lat,lon)")
	region := fs.String("region", "", "Area id or catalogue region id (e.g. austria)")
	workers := fs.Int("workers", 4, "Parallel workers")
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}

	ctx := context.Background()
	cfg, db, err := openMigratedDatabase(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-coverage: %v\n", err)
		return 1
	}
	defer db.Close()

	opts := coverage.BuildCoverageOptions{
		BaseDir: filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage"),
		Layer:   *layer,
		Region:  *region,
		Workers: *workers,
	}
	if *region != "" {
		bbox, err := coverageRegionBBox(ctx, db.Pool, *region)
		if err != nil {
			fmt.Fprintf(os.Stderr, "build-coverage: %v\n", err)
			return 1
		}
		opts.RegionBBox = bbox
	}
	if *tile != "" {
		var lat, lon int
		if _, err := fmt.Sscanf(*tile, "%d,%d", &lat, &lon); err != nil {
			fmt.Fprintf(os.Stderr, "build-coverage: invalid --tile format, expected lat,lon: %v\n", err)
			return 1
		}
		opts.TileLat = lat
		opts.TileLon = lon
		opts.SingleTile = true
	}

	if err := coverage.RunBuildCoverage(ctx, db.Pool, opts, func(current, total int64) {
		slog.Info("progress", "current", current, "total", total)
	}); err != nil {
		slog.Error("build-coverage failed", "error", err)
		return 1
	}
	return 0
}

// coverageRegionBBox resolves the --region of build-coverage to its bbox
// [minLat, minLon, maxLat, maxLon]: an area of geo_areas first (rectangle
// areas have no catalogue entry, and an area's stored bbox is what its
// coverage step builds), then the catalogue.
func coverageRegionBBox(ctx context.Context, q geodata.Querier, id string) ([4]float64, error) {
	if geodata.ValidID(id) {
		a, err := geodata.GetArea(ctx, q, id)
		switch {
		case err == nil:
			return [4]float64{a.BBox.MinLat, a.BBox.MinLon, a.BBox.MaxLat, a.BBox.MaxLon}, nil
		case !errors.Is(err, geodata.ErrNotFound):
			return [4]float64{}, fmt.Errorf("read area %q: %w", id, err)
		}
	}
	reg, ok := osm.RegionByID(id)
	if !ok {
		return [4]float64{}, fmt.Errorf("unknown region %q (use an area id or a catalogue region id, e.g. austria)", id)
	}
	return [4]float64{reg.MinLat, reg.MinLon, reg.MaxLat, reg.MaxLon}, nil
}
