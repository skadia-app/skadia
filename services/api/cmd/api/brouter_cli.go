package main

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// brouterSegmentRegions are the regions of brouter-segments; the bounds lie
// on the 5° grid of the segments.
var brouterSegmentRegions = map[string][]osm.Region{
	"alps":   {{MinLon: 5, MinLat: 45, MaxLon: 20, MaxLat: 55}},
	"dach":   {{MinLon: 5, MinLat: 45, MaxLon: 20, MaxLat: 60}, {MinLon: 0, MinLat: 50, MaxLon: 5, MaxLat: 55}},
	"europe": {{MinLon: -10, MinLat: 35, MaxLon: 40, MaxLat: 75}},
}

// Usage: api brouter-segments REGION
// Downloads the BRouter segments of a region into BROUTER_SEGMENTS_DIR
// without the database, for installations without geodata areas
// (scripts/brouter-download-segments.sh). Readable segments stay, those the
// router cannot read are replaced. Exit codes: 0 done (cells without data do
// not count as errors), 1 failure of any cell, 2 usage.
func runBRouterSegmentsCLI(args []string) int {
	regions := strings.Join(slices.Sorted(maps.Keys(brouterSegmentRegions)), ", ")
	fs := flag.NewFlagSet("brouter-segments", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: api brouter-segments REGION")
		fmt.Fprintln(fs.Output(), "Downloads missing and unreadable BRouter segments. Regions:", regions)
	}
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}
	region, ok := brouterSegmentRegions[fs.Arg(0)]
	if !ok || fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "brouter-segments: config load failed: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return downloadBRouterSegments(ctx, osm.BRouterTileIDs(region), cfg.BRouterSegmentsDir,
		osm.SegmentDownloadOptions{ProfilesDir: cfg.BRouterProfilesDir})
}

// downloadBRouterSegments downloads tiles and prints one line per tile.
func downloadBRouterSegments(ctx context.Context, tiles []string, dir string, opts osm.SegmentDownloadOptions) int {
	outcomes, err := osm.DownloadSegments(ctx, tiles, dir, opts)
	code := 0
	for _, o := range outcomes {
		if o.Outcome == osm.CellFailed {
			code = 1
			fmt.Fprintf(os.Stderr, "%s: failed: %v\n", o.Tile, o.Err)
			continue
		}
		fmt.Printf("%s: %s\n", o.Tile, o.Outcome)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "brouter-segments: %v\n", err)
		return 1
	}
	return code
}
