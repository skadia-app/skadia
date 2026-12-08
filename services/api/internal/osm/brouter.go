package osm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
)

// BRouterJarPath is the segment builder's jar. It is part of the container
// image, not configurable at run time.
const BRouterJarPath = "/brouter/brouter.jar"

// SegmentBuildWorkPrefix is the name prefix of the working directories a
// segment build creates inside the segment directory. A build removes its
// directory when it returns; a killed one leaves it behind.
const SegmentBuildWorkPrefix = ".segment-build-"

// BRouterPaths holds the filesystem paths of a segment build.
type BRouterPaths struct {
	ProfilesDir string // e.g. /data/brouter/profiles: lookups.dat and the build profiles
	DEMDir      string // e.g. /data/dem (parent of the sonny-05/ and glo30/ directories)
	Jar         string // the builder's jar; "" = BRouterJarPath
}

func (p BRouterPaths) jar() string {
	if p.Jar == "" {
		return BRouterJarPath
	}
	return p.Jar
}

// SegmentCellBuild describes the local build of one 5° segment cell.
type SegmentCellBuild struct {
	// Cell is the segment id ("E10_N45"); the result is <Cell>.rd5.
	Cell string
	// Bounds is the cell itself. When the builder writes no segment for
	// the cell, the ways of the builder's input inside Bounds decide
	// whether the cell has no data or the build failed.
	Bounds ExtractBBox
	// Clip is the box every source is cut to before the merge: the cell
	// plus a margin.
	Clip ExtractBBox
	// Sources are the map data files the cell is built from.
	Sources []string
	// SegmentsDir is the segment directory: the working directory is
	// created inside it and the result renamed into it.
	SegmentsDir string
	Paths       BRouterPaths
	// Progress, when set, is called after each tool call with the calls
	// done and SegmentCellCommands(len(Sources)).
	Progress func(done, total int64)
}

// SegmentCellResult is the outcome of a cell build that succeeded.
type SegmentCellResult struct {
	// Bytes is the size of the segment written.
	Bytes int64
	// NoData reports that the builder wrote no segment for the cell and
	// its input holds no way the builder routes on inside the cell
	// (cellHasRoutableWays). Nothing was written; an existing segment is
	// left alone.
	NoData bool
}

// mapCreatorSteps is the number of builder calls of a segment build.
const mapCreatorSteps = 3

// SegmentCellCommands returns the tool calls BuildSegmentCell makes for n
// sources (its progress total): a cut per source, merge and one version
// per object for several sources, the three builder steps.
func SegmentCellCommands(n int) int {
	c := n + mapCreatorSteps
	if n > 1 {
		c += 2
	}
	return c
}

// SegmentClipArgs returns the osmium arguments that cut the box out of src
// into out, keeping every way that crosses the box whole (the router needs
// the ways leaving the cell).
func SegmentClipArgs(src, out string, b ExtractBBox) []string {
	return []string{"extract", "--bbox", b.String(), "--strategy", "complete_ways",
		src, "-o", out, "--overwrite", "-f", osmiumPBF}
}

// BuildSegmentCell builds the segment of one cell from local map data. Each
// source is cut to b.Clip, the cuts are merged (one version per object), the
// builder runs on the result in a working directory of its own inside
// b.SegmentsDir, and only the target cell's segment is kept: it is renamed
// into b.SegmentsDir, replacing an existing file atomically. The segments of
// other cells the builder writes (the margin reaches into them) are
// discarded. The working directory is removed when the call returns.
//
// A builder that ends without error but writes no segment for the cell is
// trusted only when the input holds no routable way inside b.Bounds: the
// result is then NoData. Otherwise the build failed (the builder can end
// with exit status 0 after a worker thread died) and the existing segment
// is not touched.
func BuildSegmentCell(ctx context.Context, b SegmentCellBuild) (SegmentCellResult, error) {
	if len(b.Sources) == 0 {
		return SegmentCellResult{}, errors.New("segment build: no source file")
	}
	if b.Cell == "" || strings.ContainsAny(b.Cell, `/\.`) {
		return SegmentCellResult{}, fmt.Errorf("segment build: invalid cell %q", b.Cell)
	}
	if !(b.Bounds.MinLon < b.Bounds.MaxLon && b.Bounds.MinLat < b.Bounds.MaxLat) {
		return SegmentCellResult{}, fmt.Errorf("segment build: invalid bounds %s of cell %s", b.Bounds, b.Cell)
	}
	if err := os.MkdirAll(b.SegmentsDir, 0o755); err != nil {
		return SegmentCellResult{}, fmt.Errorf("create segments dir: %w", err)
	}
	work, err := os.MkdirTemp(b.SegmentsDir, SegmentBuildWorkPrefix+b.Cell+"-")
	if err != nil {
		return SegmentCellResult{}, fmt.Errorf("create segment work dir: %w", err)
	}
	defer os.RemoveAll(work)

	total := int64(SegmentCellCommands(len(b.Sources)))
	var done int64
	tick := func() {
		done++
		if b.Progress != nil {
			b.Progress(done, total)
		}
	}
	osmium := func(args []string) error {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if err := runOsmium(ctx, args...); err != nil {
			return err
		}
		tick()
		return nil
	}

	parts := make([]string, len(b.Sources))
	for i, src := range b.Sources {
		parts[i] = filepath.Join(work, fmt.Sprintf("clip-%d.osm.pbf", i))
		if err := osmium(SegmentClipArgs(src, parts[i], b.Clip)); err != nil {
			return SegmentCellResult{}, fmt.Errorf("cut %s: %w", filepath.Base(src), err)
		}
	}
	input := parts[0]
	if len(parts) > 1 {
		merged := filepath.Join(work, "merged.osm.pbf")
		if err := osmium(MergeArgs(parts, merged, osmiumPBF)); err != nil {
			return SegmentCellResult{}, fmt.Errorf("merge cuts: %w", err)
		}
		for _, p := range parts {
			if err := removeIfExists(p); err != nil {
				return SegmentCellResult{}, fmt.Errorf("remove cut: %w", err)
			}
		}
		input = filepath.Join(work, "input.osm.pbf")
		if err := osmium(TimeFilterArgs(merged, input, osmiumPBF)); err != nil {
			return SegmentCellResult{}, fmt.Errorf("one version per object: %w", err)
		}
		if err := removeIfExists(merged); err != nil {
			return SegmentCellResult{}, fmt.Errorf("remove merge: %w", err)
		}
	}

	output, err := runMapCreator(ctx, work, input, b.Paths, nil, tick)
	if err != nil {
		return SegmentCellResult{}, err
	}
	built := filepath.Join(output, b.Cell+".rd5")
	fi, err := os.Stat(built)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		routable, cerr := cellHasRoutableWays(ctx, work, input, b.Bounds)
		if cerr != nil {
			return SegmentCellResult{}, fmt.Errorf("segment build wrote no output for the cell; check its input: %w", cerr)
		}
		if routable > 0 {
			slog.Warn("brouter: segment build wrote no output for a cell with routable ways",
				"cell", b.Cell, "ways", routable)
			return SegmentCellResult{}, fmt.Errorf("segment build wrote no output for the cell (%d routable ways in it)", routable)
		}
		slog.Info("brouter: segment build found no data in the cell", "cell", b.Cell)
		return SegmentCellResult{NoData: true}, nil
	case err != nil:
		return SegmentCellResult{}, fmt.Errorf("stat built segment: %w", err)
	}
	if err := os.Rename(built, filepath.Join(b.SegmentsDir, b.Cell+".rd5")); err != nil {
		return SegmentCellResult{}, fmt.Errorf("move built segment: %w", err)
	}
	slog.Info("brouter: segment built", "cell", b.Cell, "sources", len(b.Sources), "bytes", fi.Size())
	return SegmentCellResult{Bytes: fi.Size()}, nil
}

// BuildBRouterSegments builds the segments of every cell the given source
// files reach and writes each through a rename, replacing existing files.
// Several files are merged first (one version per object). The working
// directory lies inside segmentsDir and is removed when the call returns.
// The osmDataDir argument is no longer used.
//
// Deprecated: segments are built per cell by BuildSegmentCell.
func (p *Pipeline) BuildBRouterSegments(ctx context.Context, paths BRouterPaths, pbfFiles []string,
	_ string, segmentsDir string, reporter ProgressReporter) error {
	if len(pbfFiles) == 0 {
		return errors.New("no PBF files to build segments from")
	}
	if err := os.MkdirAll(segmentsDir, 0o755); err != nil {
		return fmt.Errorf("create segments dir: %w", err)
	}
	work, err := os.MkdirTemp(segmentsDir, SegmentBuildWorkPrefix+"all-")
	if err != nil {
		return fmt.Errorf("create segment work dir: %w", err)
	}
	defer os.RemoveAll(work)

	input := pbfFiles[0]
	if len(pbfFiles) > 1 {
		merged := filepath.Join(work, "merged.osm.pbf")
		input = filepath.Join(work, "input.osm.pbf")
		slog.Info("brouter: merging PBF files", "count", len(pbfFiles))
		if err := runOsmium(ctx, MergeArgs(pbfFiles, merged, osmiumPBF)...); err != nil {
			return fmt.Errorf("merge PBFs: %w", err)
		}
		if err := runOsmium(ctx, TimeFilterArgs(merged, input, osmiumPBF)...); err != nil {
			return fmt.Errorf("one version per object: %w", err)
		}
		_ = removeIfExists(merged)
	}
	step := 0
	output, err := runMapCreator(ctx, work, input, paths, func(name string) {
		reporter.SetPhase("brouter_" + name)
		reporter.SetProgress(int64(step * 100 / mapCreatorSteps))
		step++
	}, nil)
	if err != nil {
		return err
	}
	matches, _ := filepath.Glob(filepath.Join(output, "*.rd5"))
	var written int
	for _, src := range matches {
		if err := os.Rename(src, filepath.Join(segmentsDir, filepath.Base(src))); err != nil {
			return fmt.Errorf("move built segment: %w", err)
		}
		written++
	}
	reporter.SetProgress(100)
	slog.Info("brouter: segment build complete", "segments_dir", segmentsDir, "written", written)
	return nil
}

// routableWayFilters are the osmium tags-filter expressions of the ways the
// builder keeps: the way context of the build profile all.brf gives every
// way with a highway, railway, waterway or route tag a finite cost and drops
// the rest. The filter takes every waterway (the profile excludes values
// unknown to lookups.dat), so it errs on the side of "has data".
var routableWayFilters = []string{"w/highway", "w/railway", "w/waterway", "w/route"}

// CellCheckArgs returns the osmium calls that count the routable ways of in
// inside cell: cut the cell (every way with a node in it), keep the
// routable ways alone, count them (the output of the last call is the
// number).
func CellCheckArgs(in, cut, ways string, cell ExtractBBox) [3][]string {
	return [3][]string{
		{"extract", "--bbox", cell.String(), "--strategy", "simple", in, "-o", cut, "--overwrite", "-f", osmiumPBF},
		append(append([]string{"tags-filter", cut}, routableWayFilters...),
			"--omit-referenced", "-o", ways, "--overwrite", "-f", osmiumPBF),
		{"fileinfo", "--extended", "--get", "data.count.ways", ways},
	}
}

// cellHasRoutableWays returns the number of ways of input inside cell the
// builder routes on. The files it writes lie in work.
func cellHasRoutableWays(ctx context.Context, work, input string, cell ExtractBBox) (int64, error) {
	calls := CellCheckArgs(input, filepath.Join(work, "cell.osm.pbf"), filepath.Join(work, "cell-ways.osm.pbf"), cell)
	for _, args := range calls[:2] {
		if err := runOsmium(ctx, args...); err != nil {
			return 0, err
		}
	}
	out, err := osmiumOutput(ctx, calls[2]...)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("osmium fileinfo: unexpected way count %q", strings.TrimSpace(string(out)))
	}
	return n, nil
}

// osmiumOutput runs osmium with args and returns its standard output; tests
// replace it.
var osmiumOutput = func(ctx context.Context, args ...string) ([]byte, error) {
	cmd := extproc.Command(ctx, "osmium", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("osmium %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("osmium %s: %w", args[0], err)
	}
	return out, nil
}

// exitOnOOM makes the JVM end with an error status when it runs out of
// heap. Without it an OutOfMemoryError in a worker thread of the builder
// kills that thread only, and the process can still exit 0 with output
// missing.
const exitOnOOM = "-XX:+ExitOnOutOfMemoryError"

// defaultBuilderJavaOpts are the JVM options of the builder when
// BROUTER_JAVA_OPTS is unset. One 5° cell built from several sources needs
// about 4 GiB of heap; 2 GiB ends in an out-of-memory error. The initial
// heap stays small: the builder shares the memory limit of the API
// process, and a JVM started with the maximum as its initial heap fills
// all of it even for a cell that needs much less (the heap only grows on
// demand and never shrinks below the initial size). The young generation
// keeps its fixed size.
var defaultBuilderJavaOpts = []string{"-Xmx4096m", "-Xms512m", "-Xmn256m"}

// builderJavaOpts returns the JVM options of the builder: BROUTER_JAVA_OPTS
// (or defaultBuilderJavaOpts) followed by exitOnOOM unless they already
// turn it on. The JVM takes the last setting of a flag, so an appended
// exitOnOOM also overrides a "-XX:-ExitOnOutOfMemoryError" in the options.
func builderJavaOpts() []string {
	opts := strings.Fields(os.Getenv("BROUTER_JAVA_OPTS"))
	if len(opts) == 0 {
		opts = slices.Clone(defaultBuilderJavaOpts)
	}
	on := false
	for _, o := range opts {
		switch o {
		case exitOnOOM:
			on = true
		case "-XX:-ExitOnOutOfMemoryError":
			on = false
		}
	}
	if !on {
		opts = append(opts, exitOnOOM)
	}
	return opts
}

// runJava runs the builder's java process in dir; tests replace it.
var runJava = func(ctx context.Context, dir string, args ...string) error {
	cmd := extproc.Command(ctx, "java", args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	return nil
}

// runMapCreator runs the three builder steps on input inside work and
// returns the directory holding the segments written. before (may be nil)
// is called with the name of each step before it starts, after (may be nil)
// when it succeeded.
func runMapCreator(ctx context.Context, work, input string, paths BRouterPaths, before func(name string),
	after func()) (string, error) {
	output := filepath.Join(work, "output")
	for _, sub := range []string{"nodetiles", "waytiles", "waytiles55", "nodes55", "unodes55", "output"} {
		if err := os.MkdirAll(filepath.Join(work, sub), 0o755); err != nil {
			return "", fmt.Errorf("create %s dir: %w", sub, err)
		}
	}
	jar := paths.jar()
	lookups := filepath.Join(paths.ProfilesDir, "lookups.dat")
	allBrf := filepath.Join(paths.ProfilesDir, "all.brf")
	trekkingBrf := filepath.Join(paths.ProfilesDir, "trekking.brf")
	softBrf := filepath.Join(paths.ProfilesDir, "softaccess.brf")

	// The elevation directories: the highest resolution as the builder's
	// "srtm1", GLO-30 as its "srtm3" fallback. They may be empty.
	srtm1Dir := filepath.Join(paths.DEMDir, "sonny-05")
	srtm3Dir := filepath.Join(paths.DEMDir, "glo30")
	_ = os.MkdirAll(srtm1Dir, 0o755)
	_ = os.MkdirAll(srtm3Dir, 0o755)

	javaOpts := builderJavaOpts()
	w := func(name string) string { return filepath.Join(work, name) }
	withOpts := func(args ...string) []string { return append(append([]string(nil), javaOpts...), args...) }
	steps := []struct {
		name string
		args []string
	}{
		{"OsmFastCutter", withOpts("-cp", jar, "-DavoidMapPolling=true", "-Ddeletetmpfiles=false", "-DuseDenseMaps=true",
			"btools.mapcreator.OsmFastCutter", lookups, w("nodetiles"), w("waytiles"), w("nodes55"), w("waytiles55"),
			w("bordernids.dat"), w("relations.dat"), w("restrictions.dat"), allBrf, trekkingBrf, softBrf, input)},
		{"PosUnifier", withOpts("-cp", jar, "-Ddeletetmpfiles=true", "-DuseDenseMaps=true",
			"btools.mapcreator.PosUnifier", w("nodes55"), w("unodes55"), w("bordernids.dat"), w("bordernodes.dat"),
			srtm1Dir, srtm3Dir)},
		{"WayLinker", withOpts("-cp", jar, "-DuseDenseMaps=true", "-DskipEncodingCheck=true",
			"btools.mapcreator.WayLinker", w("unodes55"), w("waytiles55"), w("bordernodes.dat"), w("restrictions.dat"),
			lookups, allBrf, output, "rd5")},
	}
	for i, s := range steps {
		if err := ctx.Err(); err != nil {
			return "", context.Cause(ctx)
		}
		if before != nil {
			before(s.name)
		}
		slog.Info("brouter: running step", "step", s.name, "index", i+1, "total", len(steps))
		if err := runJava(ctx, work, s.args...); err != nil {
			return "", fmt.Errorf("brouter %s failed: %w", s.name, err)
		}
		if after != nil {
			after()
		}
	}
	return output, nil
}
