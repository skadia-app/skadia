package enrichment

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The landscape fixtures are west-east lines of 0.001 degrees, about 109 m,
// which the fallback halves until no piece is longer than 10 m: sixteen
// pieces and seventeen points, one every landscapeLineStep. They lie apart
// from the other track fixtures, each test on a parallel of its own.
const (
	landscapeLinePoints = 17
	landscapeLineStep   = 0.001 / (landscapeLinePoints - 1)
	// A line in the middle of the tile 12_-141.
	landscapeWestLon = -140.50002
	// A line across the border between the tiles 12_-141 and 12_-140: its
	// last point alone lies in the eastern tile.
	landscapeCrossWestLon = -140.00097
)

func landscapeLine(lat, west float64) string {
	return fmt.Sprintf("LINESTRING(%.5f %g, %.5f %g)", west, lat, west+0.001, lat)
}

// trackPointAt returns the index of the point of a line starting at west that
// is nearest to a longitude.
func trackPointAt(west, lon float64) int {
	return int(math.Round((lon - west) / landscapeLineStep))
}

func coverageTilePath(dir, layer string, lat, lon int) string {
	return filepath.Join(dir, layer, fmt.Sprintf("%d_%d.bin", lat, lon))
}

// coverageTileHeader describes a grid of one row over the 1 degree tile with
// the south-west corner (lat, lon). Its cells are about 5 m wide, less than
// the distance between two track points.
func coverageTileHeader(lat, lon int) coverage.FCOVHeader {
	return coverage.FCOVHeader{
		Magic: [4]byte{'F', 'C', 'O', 'V'}, ResM: 5, Rows: 1, Cols: 20000,
		MinLat: float32(lat), MinLon: float32(lon), MaxLat: float32(lat + 1), MaxLon: float32(lon + 1),
	}
}

// writeCoverageTile writes the file of a layer for a tile; value gives the
// cell at a longitude.
func writeCoverageTile(t *testing.T, dir, layer string, lat, lon int, value func(lon float64) uint8) {
	t.Helper()
	h := coverageTileHeader(lat, lon)
	cells := make([]uint8, h.Cols)
	for col := range cells {
		cells[col] = value(float64(lon) + (float64(col)+0.5)/float64(h.Cols))
	}
	if err := coverage.WriteFCOV(coverageTilePath(dir, layer, lat, lon), h, cells); err != nil {
		t.Fatalf("write coverage file: %v", err)
	}
}

func everywhere(v uint8) func(float64) uint8 { return func(float64) uint8 { return v } }

// openLandscape returns a handle on a coverage directory as the process holds it.
func openLandscape(t *testing.T, dir string) *coverage.Reloadable {
	t.Helper()
	handle := coverage.NewReloadable(dir, 16)
	t.Cleanup(handle.Close)
	return handle
}

// insertLandscapeTrack creates an activity on a line with a gravel path under it.
func insertLandscapeTrack(t *testing.T, pool *pgxpool.Pool, osmID int64, line string) string {
	t.Helper()
	activityID := insertTrackAnalysisActivity(t, pool, line)
	insertTrackTestWay(t, pool, osmID, line, "path", ", surface, sac_scale", ", 'gravel', 'mountain_hiking'")
	return activityID
}

// analyseFallback runs the track analysis as a caller without recorded
// points and without routing tiles does, and returns the stored entries.
func analyseFallback(t *testing.T, pool *pgxpool.Pool, activityID string, landscape LandscapeReader) map[string]storedEnrichment {
	t.Helper()
	sources := TrackSources{Landscape: landscape}
	if err := EnrichTrackAnalysis(context.Background(), &database.DB{Pool: pool}, activityID, bothTrackAnalyses, sources, nil); err != nil {
		t.Fatalf("EnrichTrackAnalysis: %v", err)
	}
	got := readStoredEnrichments(t, pool, activityID)
	// Whatever the shares are, the rest of the fallback result stands.
	requirePercentage(t, got, "surface/gravel", 100)
	requirePercentage(t, got, "highway/path", 100)
	requirePercentage(t, got, "sac_scale/T2", 100)
	for key, e := range got {
		if e.hasRanges {
			t.Errorf("%s has ranges, the fallback stores none", key)
		}
	}
	if path := readEnrichmentPath(t, pool, activityID); path != "sql" {
		t.Errorf("enrichment path = %q, want sql", path)
	}
	return got
}

func requireNoShare(t *testing.T, got map[string]storedEnrichment, key string) {
	t.Helper()
	if e, ok := got[key]; ok {
		t.Errorf("%s stored as %.2f, want no entry", key, e.percentage)
	}
}

// The fallback measures both shares under its track points: eight of the
// seventeen on forest cells, four on cells of a protection class. It reads
// the stored track, so a caller without recorded points and a recording with
// many points get the same result.
func TestTrackAnalysisFallback_MeasuresSharesInCoverage(t *testing.T) {
	pool := testdb.Open(t)
	const lat = 12.40
	const forestPoints, protectedPoints = 8, 4
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, func(lon float64) uint8 {
		if trackPointAt(landscapeWestLon, lon) < forestPoints {
			return 1
		}
		return 0
	})
	// The protected points lie in all three classes.
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, func(lon float64) uint8 {
		if i := trackPointAt(landscapeWestLon, lon); i >= 0 && i < protectedPoints {
			return uint8(1 + i%3)
		}
		return 0
	})
	landscape := openLandscape(t, dir)

	var dense strings.Builder
	dense.WriteString("LINESTRING(")
	const vertices = 45
	for i := range vertices {
		if i > 0 {
			dense.WriteString(", ")
		}
		fmt.Fprintf(&dense, "%.7f %g", landscapeWestLon+0.001*float64(i)/(vertices-1), lat)
	}
	dense.WriteString(")")

	for name, track := range map[string]string{
		"track of two points":        landscapeLine(lat, landscapeWestLon),
		"recording with many points": dense.String(),
	} {
		t.Run(name, func(t *testing.T) {
			activityID := insertTrackAnalysisActivity(t, pool, track)
			insertTrackTestWay(t, pool, -8301001, landscapeLine(lat, landscapeWestLon), "path", ", surface, sac_scale", ", 'gravel', 'mountain_hiking'")
			got := analyseFallback(t, pool, activityID, landscape)
			requirePercentage(t, got, "forest_pct/", forestPoints*100.0/landscapeLinePoints)
			requirePercentage(t, got, "protected_pct/", protectedPoints*100.0/landscapeLinePoints)
		})
	}

	t.Run("neither forest nor protected area", func(t *testing.T) {
		empty := t.TempDir()
		writeCoverageTile(t, empty, coverage.LayerForest, 12, -141, everywhere(0))
		writeCoverageTile(t, empty, coverage.LayerProtected, 12, -141, everywhere(0))
		activityID := insertLandscapeTrack(t, pool, -8301002, landscapeLine(lat, landscapeWestLon))
		got := analyseFallback(t, pool, activityID, openLandscape(t, empty))
		// Zero as a measurement, not a missing entry.
		requirePercentage(t, got, "forest_pct/", 0)
		requirePercentage(t, got, "protected_pct/", 0)
	})
}

// A small share is stored as measured, not rounded: one point of 257 on a
// forest cell is about 0.39 %, less than the activity page shows.
func TestTrackAnalysisFallback_StoresSmallShareAsMeasured(t *testing.T) {
	pool := testdb.Open(t)
	// A line of 0.016 degrees, about 1740 m, which the fallback halves into
	// 256 pieces. Its hundredth point lies in the middle of a coverage cell;
	// the points next to it lie more than one cell away.
	const lat, west, points, forestPoint = 12.51, -140.520025, 257, 100
	const forestLon = west + forestPoint*0.016/(points-1)
	line := fmt.Sprintf("LINESTRING(%.6f %g, %.6f %g)", west, lat, west+0.016, lat)
	activityID := insertLandscapeTrack(t, pool, -8301011, line)
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, func(lon float64) uint8 {
		if math.Abs(lon-forestLon) < 0.00002 {
			return 1
		}
		return 0
	})
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(0))

	got := analyseFallback(t, pool, activityID, openLandscape(t, dir))
	forest, ok := got["forest_pct/"]
	if want := 100.0 / points; !ok || math.Abs(forest.percentage-want) > 1e-9 {
		t.Errorf("forest share = %v (stored: %v), want %v unrounded", forest.percentage, ok, want)
	}
	requirePercentage(t, got, "protected_pct/", 0)
}

// A process without a coverage reader or without a coverage directory stores
// no share, and everything else as before. Once the directory has been
// loaded, the next analysis measures.
func TestTrackAnalysisFallback_NoCoverageStoresNoShare(t *testing.T) {
	pool := testdb.Open(t)
	activityID := insertLandscapeTrack(t, pool, -8301003, landscapeLine(12.41, landscapeWestLon))

	requireNoShares(t, analyseFallback(t, pool, activityID, nil))

	dir := filepath.Join(t.TempDir(), "coverage")
	landscape := openLandscape(t, dir)
	requireNoShares(t, analyseFallback(t, pool, activityID, landscape))

	// The directory appears while the process runs. The handle reads it from
	// its next load on.
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(2))
	requireNoShares(t, analyseFallback(t, pool, activityID, landscape))
	if loaded, err := landscape.Reload(); err != nil || !loaded {
		t.Fatalf("reload = %v, %v, want the directory loaded", loaded, err)
	}
	got := analyseFallback(t, pool, activityID, landscape)
	requirePercentage(t, got, "forest_pct/", 100)
	requirePercentage(t, got, "protected_pct/", 100)
}

// A share is stored only when every track point has a value in its layer.
// One point in a tile without a file, with a file the reader refuses, outside
// of the grid of its file or on a value the layer does not know leaves that
// share unknown; the other one is stored and the analysis succeeds.
func TestTrackAnalysisFallback_ShareNeedsEveryPoint(t *testing.T) {
	pool := testdb.Open(t)
	activityID := insertLandscapeTrack(t, pool, -8301004, landscapeLine(12.42, landscapeCrossWestLon))
	// The share of the points in the western tile.
	const western = (landscapeLinePoints - 1) * 100.0 / landscapeLinePoints
	// base writes the files of both tiles except the one the case is about.
	base := func(t *testing.T, without string) string {
		dir := t.TempDir()
		writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
		writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(3))
		for _, layer := range []string{coverage.LayerForest, coverage.LayerProtected} {
			if layer != without {
				writeCoverageTile(t, dir, layer, 12, -140, everywhere(0))
			}
		}
		return dir
	}

	t.Run("no file for the tile of one point", func(t *testing.T) {
		dir := base(t, coverage.LayerForest)
		landscape := openLandscape(t, dir)
		got := analyseFallback(t, pool, activityID, landscape)
		requireNoShare(t, got, "forest_pct/")
		requirePercentage(t, got, "protected_pct/", western)

		// A file added to a loaded directory is read without a reload, and
		// the share then covers the points of both tiles.
		writeCoverageTile(t, dir, coverage.LayerForest, 12, -140, everywhere(0))
		got = analyseFallback(t, pool, activityID, landscape)
		requirePercentage(t, got, "forest_pct/", western)
		requirePercentage(t, got, "protected_pct/", western)
	})

	eastern := func(layer string) func(dir string) string {
		return func(dir string) string { return coverageTilePath(dir, layer, 12, -140) }
	}
	rewrite := func(t *testing.T, path string, change func(contents []byte) []byte) {
		t.Helper()
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, change(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, damage := range map[string]func(t *testing.T, path string){
		"no file": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		"file cut short": func(t *testing.T, path string) {
			rewrite(t, path, func(c []byte) []byte { return c[:len(c)-1] })
		},
		"file with another signature": func(t *testing.T, path string) {
			rewrite(t, path, func(c []byte) []byte { c[0] = 'X'; return c })
		},
		"grid that covers a part of the tile": func(t *testing.T, path string) {
			h := coverageTileHeader(12, -140)
			h.MinLon = -139.5
			if err := coverage.WriteFCOV(path, h, make([]uint8, h.Cols)); err != nil {
				t.Fatal(err)
			}
		},
		"cell value 255": func(t *testing.T, path string) {
			if err := coverage.WriteFCOV(path, coverageTileHeader(12, -140), slices.Repeat([]uint8{255}, 20000)); err != nil {
				t.Fatal(err)
			}
		},
		"cell value the layer does not know": func(t *testing.T, path string) {
			if err := coverage.WriteFCOV(path, coverageTileHeader(12, -140), slices.Repeat([]uint8{4}, 20000)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		for layer, other := range map[string]string{coverage.LayerForest: coverage.LayerProtected, coverage.LayerProtected: coverage.LayerForest} {
			t.Run(name+" in "+layer, func(t *testing.T) {
				dir := base(t, "")
				damage(t, eastern(layer)(dir))
				got := analyseFallback(t, pool, activityID, openLandscape(t, dir))
				requireNoShare(t, got, layer+"_pct/")
				requirePercentage(t, got, other+"_pct/", western)
			})
		}
	}
}

// Without a track point on a way the shares stay unknown: the track then lies
// where no ways were imported, and an empty cell says nothing there. A single
// point within the limit of the way search is enough, also the last one.
func TestTrackAnalysisFallback_ShareNeedsPointOnWay(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	const lat = 12.45
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(1))
	sources := TrackSources{Landscape: openLandscape(t, dir)}
	activityID := insertTrackAnalysisActivity(t, pool, landscapeLine(lat, landscapeWestLon))
	analyse := func(t *testing.T) map[string]storedEnrichment {
		t.Helper()
		if err := EnrichTrackAnalysis(ctx, db, activityID, bothTrackAnalyses, sources, nil); err != nil {
			t.Fatalf("EnrichTrackAnalysis: %v", err)
		}
		return readStoredEnrichments(t, pool, activityID)
	}

	t.Run("no way near the track", func(t *testing.T) {
		got := analyse(t)
		requireNoShares(t, got)
		requirePercentage(t, got, "surface/offroad", 100)
	})
	t.Run("nearest way beyond the limit", func(t *testing.T) {
		// A parallel way about 44 m to the north: found by the way search,
		// but farther than its limit of 25 m.
		insertTrackTestWay(t, pool, -8301005, landscapeLine(lat+0.0004, landscapeWestLon), "path", ", surface", ", 'gravel'")
		got := analyse(t)
		requireNoShares(t, got)
		requirePercentage(t, got, "surface/offroad", 100)
	})
	t.Run("last point alone on a way", func(t *testing.T) {
		// A way leading north, about 22 m east of the last point and 29 m
		// east of the one before.
		east := landscapeWestLon + 0.001 + 0.0002
		insertTrackTestWay(t, pool, -8301006, fmt.Sprintf("LINESTRING(%.5f %g, %.5f %g)", east, lat, east, lat+0.01), "path", ", surface", ", 'gravel'")
		got := analyse(t)
		requirePercentage(t, got, "forest_pct/", 100)
		requirePercentage(t, got, "protected_pct/", 100)
		requirePercentage(t, got, "surface/gravel", 100.0/landscapeLinePoints)
	})
}

// The shares belong to the surface analysis and need a track with a length.
func TestTrackAnalysisFallback_NoShareWithoutSurfacesOrLength(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	const lat = 12.46
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(1))
	sources := TrackSources{Landscape: openLandscape(t, dir)}

	activityID := insertLandscapeTrack(t, pool, -8301007, landscapeLine(lat, landscapeWestLon))
	difficultyOnly := &model.EnrichmentSettings{EnableDifficultyScales: true}
	if err := EnrichTrackAnalysis(ctx, db, activityID, difficultyOnly, sources, nil); err != nil {
		t.Fatalf("EnrichTrackAnalysis: %v", err)
	}
	got := readStoredEnrichments(t, pool, activityID)
	requirePercentage(t, got, "sac_scale/T2", 100)
	if len(got) != 1 {
		t.Errorf("stored entries = %v, want the difficulty scale only", got)
	}
	// The same track with the surface analysis is measured.
	got = analyseFallback(t, pool, activityID, sources.Landscape)
	requirePercentage(t, got, "forest_pct/", 100)
	requirePercentage(t, got, "protected_pct/", 100)

	point := fmt.Sprintf("LINESTRING(%.5f %g, %.5f %g)", landscapeWestLon, lat, landscapeWestLon, lat)
	standing := insertTrackAnalysisActivity(t, pool, point)
	if err := EnrichTrackAnalysis(ctx, db, standing, bothTrackAnalyses, sources, nil); err != nil {
		t.Fatalf("EnrichTrackAnalysis for a track without length: %v", err)
	}
	requireNoShares(t, readStoredEnrichments(t, pool, standing))
	if path := readEnrichmentPath(t, pool, standing); path != "sql" {
		t.Errorf("enrichment path of the track without length = %q, want sql", path)
	}
}

// A fallback result replaces an earlier graph result: its shares are measured
// anew and its ranges are gone. A failed fallback leaves the earlier result.
func TestTrackAnalysisFallback_ReplacesEarlierGraphResult(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(0))
	landscape := openLandscape(t, dir)
	activityID := insertLandscapeTrack(t, pool, -8301008, landscapeLine(12.47, landscapeWestLon))
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges) VALUES
			($1, 'forest_pct', '', 61.5, NULL, '[{"from":0,"to":3}]'),
			($1, 'protected_pct', '', 12, NULL, '[{"from":4,"to":5}]'),
			($1, 'surface', 'asphalt', 100, 110, '[{"from":0,"to":11}]')`, activityID); err != nil {
		t.Fatalf("insert earlier result: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_enrichment_meta (activity_id, path, resample_spacing_m)
		VALUES ($1, 'graph', $2)`, activityID, surfaceResampleM); err != nil {
		t.Fatalf("insert earlier meta: %v", err)
	}
	earlier := readEnrichmentRows(t, pool, activityID)

	failing := &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO activity_enrichment_meta")}
	err := EnrichTrackAnalysis(ctx, failing, activityID, bothTrackAnalyses, TrackSources{Landscape: landscape}, nil)
	if err == nil || !strings.Contains(err.Error(), "enrichment meta") {
		t.Fatalf("EnrichTrackAnalysis with a failing meta write: err = %v, want the meta write to fail", err)
	}
	if kept := readEnrichmentRows(t, pool, activityID); !slices.Equal(kept, earlier) {
		t.Errorf("earlier result after a failed fallback = %v, want it unchanged: %v", kept, earlier)
	}
	if path := readEnrichmentPath(t, pool, activityID); path != "graph" {
		t.Errorf("enrichment path after a failed fallback = %q, want graph", path)
	}

	got := analyseFallback(t, pool, activityID, landscape)
	requirePercentage(t, got, "forest_pct/", 100)
	requirePercentage(t, got, "protected_pct/", 0)
	if _, ok := got["surface/asphalt"]; ok {
		t.Error("earlier surface entry survived the fallback")
	}

	// A process without coverage for the track replaces measured shares by
	// unknown ones.
	requireNoShares(t, analyseFallback(t, pool, activityID, nil))
}

// The analysis reads the state the reader of the process has loaded: a file
// it has mapped keeps its values after it was deleted, until the next load.
func TestTrackAnalysisFallback_ReadsTheLoadedState(t *testing.T) {
	pool := testdb.Open(t)
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(0))
	landscape := openLandscape(t, dir)
	activityID := insertLandscapeTrack(t, pool, -8301009, landscapeLine(12.48, landscapeWestLon))

	requirePercentage(t, analyseFallback(t, pool, activityID, landscape), "forest_pct/", 100)

	if err := os.Remove(coverageTilePath(dir, coverage.LayerForest, 12, -141)); err != nil {
		t.Fatal(err)
	}
	requirePercentage(t, analyseFallback(t, pool, activityID, landscape), "forest_pct/", 100)

	if _, err := landscape.Reload(); err != nil {
		t.Fatal(err)
	}
	got := analyseFallback(t, pool, activityID, landscape)
	requireNoShare(t, got, "forest_pct/")
	requirePercentage(t, got, "protected_pct/", 0)
}

// tilesEverywhere is a graph reader with one graph for every place. The track
// analysis asks it for nothing else.
type tilesEverywhere struct {
	routing.GraphReader
	g *graph.Graph
}

func (r tilesEverywhere) HasTilesFor(_, _, _, _ float64) bool { return true }
func (r tilesEverywhere) GraphAt(_, _ float64) *graph.Graph   { return r.g }

// With routing tiles the analysis takes the shares from the tiles, with their
// ranges, whether or not the process has a coverage reader.
func TestTrackAnalysisGraphPath_IgnoresCoverageReader(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	// Coverage that contradicts the tiles: no forest, all protected.
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(0))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(3))
	tiles := tilesEverywhere{g: trackTestGraph(60)}

	var results [][]string
	for _, sources := range []TrackSources{
		{Graph: tiles},
		{Graph: tiles, Landscape: openLandscape(t, dir)},
	} {
		activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
		if err := EnrichTrackAnalysis(ctx, db, activityID, bothTrackAnalyses, sources, trackTestStream()); err != nil {
			t.Fatalf("EnrichTrackAnalysis: %v", err)
		}
		if path := readEnrichmentPath(t, pool, activityID); path != "graph" {
			t.Fatalf("enrichment path = %q, want graph", path)
		}
		got := readStoredEnrichments(t, pool, activityID)
		requirePercentage(t, got, "forest_pct/", 60)
		requirePercentage(t, got, "protected_pct/", 0)
		if !got["forest_pct/"].hasRanges {
			t.Error("forest share of the graph path has no ranges")
		}
		results = append(results, readEnrichmentRows(t, pool, activityID))
	}
	if !slices.Equal(results[0], results[1]) {
		t.Errorf("graph result with a coverage reader = %v, without = %v, want the same", results[1], results[0])
	}
}

// tilesNowhere is a graph reader of a process that has routing tiles, but
// none for the track.
type tilesNowhere struct{ routing.GraphReader }

func (tilesNowhere) HasTilesFor(_, _, _, _ float64) bool { return false }

// An activity can change between the two paths with every analysis. Each run
// replaces the shares, the ranges and the mark of the path of the run before,
// also when the process has a tile reader that lacks the tiles of the track.
func TestTrackAnalysis_ChangesBetweenTilesAndFallback(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	// Coverage that differs from the tiles: no forest, all protected.
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(0))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(3))
	landscape := openLandscape(t, dir)
	activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
	insertTrackTestWay(t, pool, -8301012, trackTestLine, "path", ", surface", ", 'gravel'")

	analyse := func(graph routing.GraphReader, wantPath string, wantForest, wantProtected float64, wantRanges bool) {
		t.Helper()
		sources := TrackSources{Graph: graph, Landscape: landscape}
		if err := EnrichTrackAnalysis(ctx, db, activityID, bothTrackAnalyses, sources, trackTestStream()); err != nil {
			t.Fatalf("EnrichTrackAnalysis: %v", err)
		}
		if path := readEnrichmentPath(t, pool, activityID); path != wantPath {
			t.Fatalf("enrichment path = %q, want %q", path, wantPath)
		}
		got := readStoredEnrichments(t, pool, activityID)
		requirePercentage(t, got, "forest_pct/", wantForest)
		requirePercentage(t, got, "protected_pct/", wantProtected)
		// The tiles give ranges for the forest they hold; the fallback gives
		// none for either share.
		if got["forest_pct/"].hasRanges != wantRanges || (!wantRanges && got["protected_pct/"].hasRanges) {
			t.Errorf("ranges of the %s result: forest %v, protected %v; want forest ranges: %v",
				wantPath, got["forest_pct/"].hasRanges, got["protected_pct/"].hasRanges, wantRanges)
		}
	}
	tiles := tilesEverywhere{g: trackTestGraph(60)}
	analyse(tilesNowhere{}, "sql", 0, 100, false)
	analyse(tiles, "graph", 60, 0, true)
	analyse(tilesNowhere{}, "sql", 0, 100, false)
}

// Every way into the track analysis inside this package hands it the coverage
// reader it was given.
func TestTrackAnalysisFallback_CallersPassTheCoverageReader(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	const lat = 12.49
	dir := t.TempDir()
	writeCoverageTile(t, dir, coverage.LayerForest, 12, -141, everywhere(1))
	writeCoverageTile(t, dir, coverage.LayerProtected, 12, -141, everywhere(2))
	sources := TrackSources{Landscape: openLandscape(t, dir)}
	insertTrackTestWay(t, pool, -8301010, landscapeLine(lat, landscapeWestLon), "path", ", surface", ", 'gravel'")

	callers := map[string]func(userID, activityID string) error{
		"import and rebuild": func(userID, activityID string) error {
			return RunImportGeo(ctx, db, userID, activityID, "hiking", false, sources)
		},
		"surfaces re-evaluation": func(userID, activityID string) error {
			var segments database.SegmentCollector
			return reEnrichActivity(ctx, db, userID, activityID, []string{"surfaces"}, nil, sources, &segments)
		},
		"stage 1 with geo data": func(userID, activityID string) error {
			runStage1TrackEnrichment(ctx, db, userID, activityID, &model.ActivityData{HasGPS: true, SportType: "hiking"}, true, sources, false)
			return nil
		},
	}
	for name, call := range callers {
		t.Run(name, func(t *testing.T) {
			activityID := insertTrackAnalysisActivity(t, pool, landscapeLine(lat, landscapeWestLon))
			var userID string
			if err := pool.QueryRow(ctx, `UPDATE activities SET has_gps = true WHERE id = $1 RETURNING user_id`, activityID).Scan(&userID); err != nil {
				t.Fatalf("mark the activity as recorded with GPS: %v", err)
			}
			if err := call(userID, activityID); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got := readStoredEnrichments(t, pool, activityID)
			requirePercentage(t, got, "forest_pct/", 100)
			requirePercentage(t, got, "protected_pct/", 100)
			if path := readEnrichmentPath(t, pool, activityID); path != "sql" {
				t.Errorf("enrichment path = %q, want sql", path)
			}
		})
	}
}
