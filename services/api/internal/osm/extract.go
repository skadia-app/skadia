package osm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
)

// Rectangle extracts: the part of one or more source files inside a
// rectangle, merged into one file that the import reads like a source file.
//
// Each source contributes the objects inside the rectangle (relations that
// touch it completed by the smart strategy); a country source contributes
// its country boundaries as well (relations with admin_level=2 and their
// members), so the import sees the whole boundary of the country and not
// only its part inside the rectangle. The parts are merged and then reduced
// to one version per object: sources patched at different moments can hold
// different versions of an object at their common border, and the merge
// keeps both, which the importer refuses ("input data is not ordered").

// ExtractSource is one source file of a rectangle extract.
type ExtractSource struct {
	// Path is the source file.
	Path string
	// CountryBoundaries adds the country boundaries of the file (for a
	// source that is a country or territory file).
	CountryBoundaries bool
}

// ExtractBBox is the rectangle of an extract in degrees.
type ExtractBBox struct {
	MinLon, MinLat, MaxLon, MaxLat float64
}

// String returns the rectangle as osmium's --bbox value
// "minLon,minLat,maxLon,maxLat".
func (b ExtractBBox) String() string {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return f(b.MinLon) + "," + f(b.MinLat) + "," + f(b.MaxLon) + "," + f(b.MaxLat)
}

// osmiumPBF is the output format of every intermediate and final file: the
// names end in ".tmp", so osmium cannot take the format from them.
const osmiumPBF = "pbf"

// ExtractBBoxArgs returns the osmium arguments that cut the rectangle out of
// src into out, completing the multipolygon and boundary relations that
// touch it.
func ExtractBBoxArgs(src, out string, b ExtractBBox) []string {
	return []string{"extract", "--bbox", b.String(), "--strategy", "smart", "-S", "types=multipolygon,boundary",
		src, "-o", out, "--overwrite", "-f", osmiumPBF}
}

// CountryBoundaryArgs returns the osmium arguments that copy the relations
// with admin_level=2 of src, with their members, into out.
func CountryBoundaryArgs(src, out string) []string {
	return []string{"tags-filter", src, "r/admin_level=2", "-o", out, "--overwrite", "-f", osmiumPBF}
}

// MergeArgs returns the osmium arguments that merge the sorted files inputs
// into out.
func MergeArgs(inputs []string, out, format string) []string {
	args := append([]string{"merge"}, inputs...)
	return append(args, "-o", out, "--overwrite", "-f", format)
}

// TimeFilterArgs returns the osmium arguments that keep, of every object of
// in, only the version valid now. in is always a PBF written by a merge; its
// format is named because a temporary name carries no usable extension.
func TimeFilterArgs(in, out, format string) []string {
	return []string{"time-filter", "-F", osmiumPBF, in, "-o", out, "--overwrite", "-f", format}
}

// runOsmium runs osmium with args; tests replace it.
var runOsmium = func(ctx context.Context, args ...string) error {
	out, err := extproc.Command(ctx, "osmium", args...).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		msg := strings.TrimSpace(string(out))
		if len(msg) > 500 {
			msg = "…" + msg[len(msg)-500:]
		}
		if msg != "" {
			return fmt.Errorf("osmium %s: %w: %s", args[0], err, msg)
		}
		return fmt.Errorf("osmium %s: %w", args[0], err)
	}
	return nil
}

// ExtractCommands returns the number of osmium calls BuildExtract makes for
// sources (its progress total).
func ExtractCommands(sources []ExtractSource) int {
	n := 2 // merge, time-filter
	for _, s := range sources {
		n++
		if s.CountryBoundaries {
			n++
		}
	}
	return n
}

// BuildExtract writes the rectangle extract of sources to out. The parts and
// the merge are written into workDir, which must exist and belong to this
// call; out is written in place (callers write to a temporary name and
// rename). The parts are removed once merged and the merge once filtered, so
// at most two copies of the extract are on disk at a time: the parts and the
// merge, then the merge and out. progress, when set, is called after every
// osmium call with the calls done and ExtractCommands(sources).
func BuildExtract(ctx context.Context, workDir string, b ExtractBBox, sources []ExtractSource, out string,
	progress func(done, total int64)) error {
	if len(sources) == 0 {
		return errors.New("extract: no source")
	}
	total := int64(ExtractCommands(sources))
	var done int64
	step := func(args []string) error {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if err := runOsmium(ctx, args...); err != nil {
			return err
		}
		done++
		if progress != nil {
			progress(done, total)
		}
		return nil
	}
	var parts []string
	for i, s := range sources {
		part := filepath.Join(workDir, fmt.Sprintf("part-%d.osm.pbf", i))
		if err := step(ExtractBBoxArgs(s.Path, part, b)); err != nil {
			return fmt.Errorf("extract %s: %w", filepath.Base(s.Path), err)
		}
		parts = append(parts, part)
		if s.CountryBoundaries {
			a2 := filepath.Join(workDir, fmt.Sprintf("country-%d.osm.pbf", i))
			if err := step(CountryBoundaryArgs(s.Path, a2)); err != nil {
				return fmt.Errorf("country boundaries of %s: %w", filepath.Base(s.Path), err)
			}
			parts = append(parts, a2)
		}
	}
	merged := filepath.Join(workDir, "merged.osm.pbf")
	if err := step(MergeArgs(parts, merged, osmiumPBF)); err != nil {
		return fmt.Errorf("merge extract parts: %w", err)
	}
	for _, p := range parts {
		if err := removeIfExists(p); err != nil {
			return fmt.Errorf("remove extract part: %w", err)
		}
	}
	if err := step(TimeFilterArgs(merged, out, osmiumPBF)); err != nil {
		return fmt.Errorf("one version per object: %w", err)
	}
	if err := removeIfExists(merged); err != nil {
		return fmt.Errorf("remove merged extract: %w", err)
	}
	return nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// mergeLatest merges the sorted files inputs into out and keeps one version
// per object (the one valid now). The merge is written beside out under a
// temporary name and removed afterwards.
func mergeLatest(ctx context.Context, inputs []string, out, format string) error {
	merged := out + ".merge.tmp"
	defer os.Remove(merged)
	if err := runOsmium(ctx, MergeArgs(inputs, merged, osmiumPBF)...); err != nil {
		return err
	}
	return runOsmium(ctx, TimeFilterArgs(merged, out, format)...)
}
