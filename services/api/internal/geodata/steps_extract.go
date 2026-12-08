package geodata

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// CodeExtractFailed: cutting the rectangle out of its sources failed.
const CodeExtractFailed = "osm_extract_failed"

// extractWorkPrefix starts the name of the directory, inside the OSM data
// directory, that holds the parts of one extract while it is built.
const extractWorkPrefix = ".osm-extract-"

// The extract of a rectangle area is <OSM_DATA_DIR>/<area id>-latest.osm.pbf
// (Dirs.SourcePath of the area id: area ids never collide with catalogue
// ids). It is written to extractTempPath and renamed when complete, and it is
// kept after the import.

// extractTempPath is the name the extract is written to before it is renamed
// into place.
func extractTempPath(path string) string { return path + ".tmp" }

// extractWorkDir is the directory of the parts of the extract of area id.
func extractWorkDir(osmDir, id string) string { return filepath.Join(osmDir, extractWorkPrefix+id) }

// sourceClasses are the catalogue classes a rectangle may take sources of.
var sourceClasses = []osm.RegionClass{osm.ClassCountry, osm.ClassTerritory, osm.ClassSubdivision}

// sourcesInvalid checks the stored sources of an area against its kind: a
// catalogue area has exactly one source, itself; a rectangle has one or
// more distinct catalogue sources of class country, territory or
// subdivision. A row that breaks this waits for an admin (CodeSourcesInvalid)
// instead of failing every day.
func sourcesInvalid(a Area) error {
	bad := func(reason string) error {
		return &StepError{Code: CodeSourcesInvalid, Params: map[string]any{"sources": slices.Clone(a.SourceIDs)},
			Message: fmt.Sprintf("area %s (%s): %s", a.ID, a.Kind, reason)}
	}
	switch a.Kind {
	case AreaKindCatalog:
		if len(a.SourceIDs) != 1 || a.SourceIDs[0] != a.ID {
			return bad("a catalogue area has exactly one source, itself")
		}
	case AreaKindBBox:
		if len(a.SourceIDs) == 0 {
			return bad("a rectangle has no source")
		}
		for i, id := range a.SourceIDs {
			if slices.Contains(a.SourceIDs[:i], id) {
				return bad("source " + id + " is listed twice")
			}
			r, ok := osm.RegionByID(id)
			if !ok {
				return bad("source " + id + " is not in the catalogue")
			}
			if !slices.Contains(sourceClasses, r.Class) {
				return bad("source " + id + " is a " + string(r.Class))
			}
		}
	default:
		return bad("unknown kind")
	}
	return nil
}

// osmExtract cuts the rectangle out of each source and merges the parts into
// the area's extract (osm.BuildExtract), written under a temporary name and
// renamed when complete. A stopped or failed build leaves the previous
// extract in place.
func (s *steps) osmExtract(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if a.Kind != AreaKindBBox || !a.HasFeature(FeatureOSMData) {
		return StepResult{NoWork: true}, nil
	}
	if err := sourcesInvalid(a); err != nil {
		return StepResult{}, err
	}
	if s.cfg.Dirs.OSM == "" {
		return StepResult{}, volumeMissing(tasks.VolumeOSM)
	}
	path, err := s.cfg.Dirs.SourcePath(a.ID)
	if err != nil {
		return StepResult{}, err
	}
	oldSize, _, existed, err := statFile(path)
	if err != nil {
		return StepResult{}, fmt.Errorf("extract of %s: %w", a.ID, err)
	}
	size, sourceBytes, err := s.buildExtract(ctx, a, path, newStepProgress(in.Reporter))
	if err != nil {
		return StepResult{}, err
	}
	res := StepResult{Wrote: true, Stats: StepStats{SourceBytes: sourceBytes}}
	if added := size - oldSize; !existed || added > 0 {
		if !existed {
			added = size
		}
		res.Stats.VolumeBytes = map[string]int64{tasks.VolumeOSM: added}
	}
	return res, nil
}

// buildExtract writes the extract of a to path and returns its size and the
// bytes of the sources it read. Every source file must be on disk.
func (s *steps) buildExtract(ctx context.Context, a Area, path string, prog *stepProgress) (int64, int64, error) {
	var (
		srcs        []osm.ExtractSource
		sourceBytes int64
	)
	for _, id := range a.SourceIDs {
		p, err := s.cfg.Dirs.SourcePath(id)
		if err != nil {
			return 0, 0, err
		}
		n, _, ok, err := statFile(p)
		if err != nil {
			return 0, 0, fmt.Errorf("source file of %s: %w", id, err)
		}
		if !ok {
			return 0, 0, &StepError{Code: CodeSourceMissing, Params: map[string]any{"source": id},
				Message: "source file of " + id + " is not on disk"}
		}
		r, _ := osm.RegionByID(id)
		srcs = append(srcs, osm.ExtractSource{Path: p,
			CountryBoundaries: r.Class == osm.ClassCountry || r.Class == osm.ClassTerritory})
		sourceBytes += n
	}

	work := extractWorkDir(s.cfg.Dirs.OSM, a.ID)
	tmp := extractTempPath(path)
	_ = os.RemoveAll(work)
	_ = os.Remove(tmp)
	if err := os.Mkdir(work, 0o755); err != nil {
		return 0, 0, fmt.Errorf("extract of %s: %w", a.ID, err)
	}
	defer os.RemoveAll(work)

	slog.Info("geodata: cutting the rectangle out of its sources", "area", a.ID, "sources", a.SourceIDs)
	b := osm.ExtractBBox{MinLon: a.BBox.MinLon, MinLat: a.BBox.MinLat, MaxLon: a.BBox.MaxLon, MaxLat: a.BBox.MaxLat}
	if err := osm.BuildExtract(ctx, work, b, srcs, tmp, prog.report); err != nil {
		_ = os.Remove(tmp)
		if ctx.Err() != nil {
			return 0, 0, stopped(ctx)
		}
		return 0, 0, &StepError{Code: CodeExtractFailed, Message: err.Error(), Err: err}
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return 0, 0, fmt.Errorf("extract of %s: move result: %w", a.ID, err)
	}
	size, _, _, err := statFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("extract of %s: %w", a.ID, err)
	}
	slog.Info("geodata: extract written", "area", a.ID, "bytes", size)
	return size, sourceBytes, nil
}

// ensureExtract makes sure the extract an import of a reads is on disk and
// not older than any of its source files, and builds it otherwise: the
// extract step does not run for a mere category change, and a step done in
// an attempt is not repeated even when another area's run patched a shared
// source in between. The import records the sources' states as it finds
// them, so it must not read an extract cut from older files.
func (s *steps) ensureExtract(ctx context.Context, a Area, path string, prog *stepProgress) error {
	_, extractTime, ok, err := statFile(path)
	if err != nil {
		return fmt.Errorf("extract of %s: %w", a.ID, err)
	}
	stale := !ok
	for _, id := range a.SourceIDs {
		if stale {
			break
		}
		p, err := s.cfg.Dirs.SourcePath(id)
		if err != nil {
			return err
		}
		if _, t, ok, err := statFile(p); err == nil && ok && t.After(extractTime) {
			stale = true
		}
	}
	if !stale {
		return nil
	}
	slog.Info("geodata: extract missing or older than its sources, cutting it again", "area", a.ID)
	_, _, err = s.buildExtract(ctx, a, path, prog)
	return err
}
