package geodata

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Message code a removal reports in the run when a file could not be
// deleted (the area is removed all the same).
const MessageSourceFileKept = "geodata.source_remove.file_kept"

// osmRemove removes the area's map data: its rows in the OSM tables (rows
// shared with other areas stay), the staging schema a killed import of the
// area left behind, and its import record. It runs without a disk check and
// with the disk guard paused (the reconciler), so that it can free a full
// disk. It reports OSMChanged when the area had rows before (or that could
// not be read).
func (s *steps) osmRemove(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if s.cfg.Pipeline == nil {
		return StepResult{}, unavailable(StepOSMRemove, "OSM pipeline")
	}
	hadRows := s.regionHadRows(ctx, a.ID)
	if err := s.cfg.Pipeline.ClearRegionData(ctx, a.ID); err != nil {
		if ctx.Err() != nil {
			return StepResult{}, stopped(ctx)
		}
		return StepResult{}, &StepError{Code: CodeOSMRemoveFailed, Message: err.Error(), Err: err}
	}
	// The rows are gone: record the rest also when the run is being stopped.
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if err := s.cfg.Pipeline.DropStagingSchema(rctx, a.ID); err != nil {
		// Only space is lost; the next sweep at a run start drops it.
		slog.Warn("geodata: dropping the staging schema of the area failed", "area", a.ID, "error", err)
	}
	if _, err := s.cfg.DB.Exec(rctx, `DELETE FROM osm_import_regions WHERE region_id = $1`, a.ID); err != nil {
		return StepResult{Wrote: true, OSMChanged: hadRows}, &StepError{Code: CodeOSMRemoveFailed, Message: "delete import record: " + err.Error(), Err: err}
	}
	if s.cfg.OSMRemoved != nil {
		s.cfg.OSMRemoved()
	}
	s.reload(rctx, ReloadOSM)
	slog.Info("geodata: map data of area removed", "area", a.ID)
	return StepResult{Wrote: true, OSMChanged: hadRows}, nil
}

// regionHadRows reports whether the OSM tables hold rows of the area before
// its removal. When that cannot be read it answers true: a removal that may
// have changed rows is reported as one.
func (s *steps) regionHadRows(ctx context.Context, id string) bool {
	tables, err := sourceRegionTables(ctx, s.cfg.DB)
	if err == nil {
		var has bool
		if has, err = regionHasRows(ctx, s.cfg.DB, tables, id); err == nil {
			return has
		}
	}
	if ctx.Err() == nil {
		slog.Warn("geodata: reading the map data of the area before its removal failed", "area", id, "error", err)
	}
	return true
}

// sourceRemove deletes the source files of the area that no other area with
// osm_data lists (checked now, in the run): the file, its filtered copy and
// what an interrupted fetch left beside it. Areas without osm_data (a
// map-only area, for example) list sources but never use their files. The source row goes back to known and
// keeps its size for later plans. A file that cannot be deleted is reported
// in the run; its row stays as it is and the step succeeds.
func (s *steps) sourceRemove(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	rep := in.Reporter
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	res := StepResult{}
	if s.cfg.Dirs.OSM != "" {
		// Diff downloads of a killed patch cannot be told apart by source;
		// the run holds the geodata resource, so none is in use.
		removeStaleTemps(s.cfg.Dirs.OSM, patchTempPatterns, time.Now())
	}
	for _, id := range a.SourceIDs {
		var shared bool
		if err := s.cfg.DB.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM geo_areas WHERE id <> $1 AND $2 = ANY(source_ids) AND $3 = ANY(features))`,
			a.ID, id, string(FeatureOSMData)).Scan(&shared); err != nil {
			return res, fmt.Errorf("users of source %s: %w", id, err)
		}
		if shared {
			slog.Info("geodata: source kept, another area uses it", "area", a.ID, "source", id)
			continue
		}
		if s.cfg.Dirs.OSM == "" {
			slog.Warn("geodata: source files not removed, OSM data directory not configured", "source", id)
			rep.SetMessage(MessageSourceFileKept, map[string]any{"source": id, "reason": "volume_not_configured"})
			continue
		}
		path, err := s.cfg.Dirs.SourcePath(id)
		if err != nil {
			return res, err
		}
		freed, err := removeSourceFiles(s.cfg.Dirs.OSM, path)
		if freed > 0 {
			res.Wrote = true
			if res.Stats.VolumeBytes == nil {
				res.Stats.VolumeBytes = map[string]int64{}
			}
			res.Stats.VolumeBytes[tasks.VolumeOSM] -= freed
		}
		if err != nil {
			slog.Warn("geodata: source file could not be deleted", "source", id, "error", err)
			rep.SetMessage(MessageSourceFileKept, map[string]any{"source": id, "error": err.Error()})
			continue
		}
		rctx, cancel := recordContext(ctx)
		_, err = s.cfg.DB.Exec(rctx, `
			UPDATE geo_sources
			   SET state = 'known', size_checked_at = CASE WHEN state = 'present' THEN now() ELSE size_checked_at END,
			       sequence = NULL, source_timestamp = NULL, download_validator = NULL, error = NULL, updated_at = now()
			 WHERE id = $1`, id)
		cancel()
		if err != nil {
			return res, fmt.Errorf("reset source %s: %w", id, err)
		}
		slog.Info("geodata: source files removed", "source", id, "freed_bytes", freed)
	}
	if a.Kind == AreaKindBBox {
		s.removeExtract(a, rep, &res)
	}
	return res, nil
}

// removeExtract deletes the extract of a rectangle area with its filtered
// copy and what an interrupted build left beside it. A file that cannot be
// deleted is reported in the run.
func (s *steps) removeExtract(a Area, rep tasks.Reporter, res *StepResult) {
	if s.cfg.Dirs.OSM == "" {
		slog.Warn("geodata: extract not removed, OSM data directory not configured", "area", a.ID)
		rep.SetMessage(MessageSourceFileKept, map[string]any{"source": a.ID, "reason": "volume_not_configured"})
		return
	}
	path, err := s.cfg.Dirs.SourcePath(a.ID)
	if err != nil {
		rep.SetMessage(MessageSourceFileKept, map[string]any{"source": a.ID, "error": err.Error()})
		return
	}
	work := extractWorkDir(s.cfg.Dirs.OSM, a.ID)
	freed := treeSize(work)
	if err := os.RemoveAll(work); err != nil {
		freed = 0
		slog.Warn("geodata: parts of the extract could not be deleted", "area", a.ID, "error", err)
	}
	n, err := removeSourceFiles(s.cfg.Dirs.OSM, path)
	freed += n
	if freed > 0 {
		res.Wrote = true
		if res.Stats.VolumeBytes == nil {
			res.Stats.VolumeBytes = map[string]int64{}
		}
		res.Stats.VolumeBytes[tasks.VolumeOSM] -= freed
	}
	if err != nil {
		slog.Warn("geodata: extract could not be deleted", "area", a.ID, "error", err)
		rep.SetMessage(MessageSourceFileKept, map[string]any{"source": a.ID, "error": err.Error()})
		return
	}
	slog.Info("geodata: extract removed", "area", a.ID, "freed_bytes", freed)
}

// sourceFilePaths returns the files that belong to a source file or a
// rectangle's extract: the file, its filtered copy and the filter's
// temporary output, its part file, its patch output and the extract's
// temporary output.
func sourceFilePaths(path string) []string {
	stem := strings.TrimSuffix(path, ".osm.pbf")
	filtered := osm.FilteredPath(path)
	return []string{path, filtered, osm.FilteredTempPath(filtered), osm.PartPath(path), stem + "-patched.osm.pbf",
		extractTempPath(path)}
}

// ---------------------------------------------------------------------------
// Clearing up after killed runs
// ---------------------------------------------------------------------------

// Temporary names the steps' tools write and rename or remove when they
// return; a killed run leaves them. Each pattern matches entries directly
// inside the directory it is listed for.
var (
	// patchTempPatterns (OSM data directory): the diff downloads of a patch
	// (directories). They cannot be told apart by source.
	patchTempPatterns = []string{".osm-patch-*"}
	// osmTempPatterns (OSM data directory): the diff downloads, the patch
	// output, the filter's temporary output, the parts of a rectangle's
	// extract (directories), its temporary output and the merged input of
	// the earlier segment build.
	osmTempPatterns = append(slices.Clone(patchTempPatterns), "*-patched.osm.pbf", "*-filtered.osm.pbf.tmp",
		extractWorkPrefix+"*", "*"+SourceFileSuffix+".tmp", segmentMergedName)
	// demTempPatterns (DEM_DATA_DIR/glo30_tiles): the per-call conversion
	// directories of the elevation download.
	demTempPatterns = []string{"download-*"}
	// coverageTempPatterns (each layer directory of the coverage base
	// directory): grid files being written.
	coverageTempPatterns = []string{".*.tmp"}
	// segmentDownloadTempPatterns (segment directory): segments being
	// downloaded.
	segmentDownloadTempPatterns = []string{"*.rd5.tmp"}
	// segmentBuildTempPatterns (segment directory): the work directories of
	// the local segment build (clipped and merged map data, builder output),
	// and the one of the earlier segment build.
	segmentBuildTempPatterns = []string{osm.SegmentBuildWorkPrefix + "*", segmentWorkDir}
	// segmentTempPatterns: everything of the segment directory above.
	segmentTempPatterns = slices.Concat(segmentDownloadTempPatterns, segmentBuildTempPatterns)
	// tileTempPatterns (routing tile directory): tiles being written (by the
	// build and by the landmark preprocessing).
	tileTempPatterns = []string{"tile_*.bin.tmp"}
	// landmarkTempPatterns (routing tile directory): landmark checkpoints
	// being written.
	landmarkTempPatterns = []string{"lm_ckpt_*.tmp"}
	// landmarkCheckpointPatterns (routing tile directory): complete landmark
	// checkpoints. They stay after a killed run: the landmark phase decides
	// whether a later preprocessing reuses them.
	landmarkCheckpointPatterns = []string{"landmark_checkpoint_*.bin"}
	// routingTempPatterns: the temporary files of the routing tile directory.
	routingTempPatterns = slices.Concat(tileTempPatterns, landmarkTempPatterns)
)

// demTempSubdir is the GeoTIFF directory of the elevation download inside
// DEM_DATA_DIR (dem.DefaultDEMSourceConfig's TempDir).
const demTempSubdir = "glo30_tiles"

// prepareRun clears up after killed runs (RunPreparer): staging schemas
// of imports and the temporary files of the steps, older than the run.
func (s *steps) prepareRun(ctx context.Context, started time.Time) {
	if s.cfg.Pipeline != nil {
		dropped, err := s.cfg.Pipeline.DropStagingSchemas(ctx)
		if len(dropped) > 0 {
			slog.Info("geodata: dropped staging schemas of killed imports", "schemas", dropped)
		}
		if err != nil {
			slog.Warn("geodata: dropping staging schemas of killed imports failed", "error", err)
		}
	}
	d := s.cfg.Dirs
	var freed int64
	if d.OSM != "" {
		freed += removeStaleTemps(d.OSM, osmTempPatterns, started)
	}
	if d.DEM != "" {
		freed += removeStaleTemps(filepath.Join(d.DEM, demTempSubdir), demTempPatterns, started)
	}
	if d.BRouter != "" {
		freed += removeStaleTemps(d.BRouter, segmentTempPatterns, started)
	}
	if d.Routing != "" {
		freed += removeStaleTemps(d.Routing, routingTempPatterns, started)
	}
	if d.Coverage != "" {
		// Every layer directory, the internal inputs beside the layers
		// included.
		layers, err := os.ReadDir(d.Coverage)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("geodata: listing coverage layers failed", "dir", d.Coverage, "error", err)
		}
		for _, l := range layers {
			if l.IsDir() {
				freed += removeStaleTemps(filepath.Join(d.Coverage, l.Name()), coverageTempPatterns, started)
			}
		}
	}
	if freed > 0 {
		slog.Info("geodata: removed temporary files of killed runs", "freed_bytes", freed)
	}
}

// removeStaleTemps removes the entries directly inside dir that match one
// of patterns and were last modified before cutoff (files, and directories
// with their content). Symbolic links are left alone. It returns the bytes
// freed; failures are logged. A missing dir is fine.
func removeStaleTemps(dir string, patterns []string, cutoff time.Time) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("geodata: listing temporary files failed", "dir", dir, "error", err)
		}
		return 0
	}
	var freed int64
	for _, e := range entries {
		name := e.Name()
		if !slices.ContainsFunc(patterns, func(p string) bool { ok, _ := filepath.Match(p, name); return ok }) {
			continue
		}
		p := filepath.Join(dir, name)
		fi, err := os.Lstat(p)
		if err != nil || !fi.ModTime().Before(cutoff) {
			continue
		}
		var size int64
		switch {
		case fi.Mode().IsRegular():
			size = fi.Size()
		case fi.IsDir():
			size = treeSize(p)
		default:
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			slog.Warn("geodata: removing a temporary file failed", "path", p, "error", err)
			continue
		}
		slog.Info("geodata: removed a temporary file of a killed run", "path", p, "bytes", size)
		freed += size
	}
	return freed
}

// treeSize returns the bytes of the regular files below dir.
func treeSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// removeSourceFiles deletes the files of a source file. Every path is
// verified to lie directly inside dir. It returns the bytes freed and the
// errors of files that could not be deleted (missing files are fine).
func removeSourceFiles(dir, path string) (int64, error) {
	base := filepath.Clean(dir)
	var (
		freed int64
		errs  []error
	)
	for _, p := range sourceFilePaths(path) {
		rel, err := filepath.Rel(base, p)
		if err != nil || rel != filepath.Base(p) || strings.HasPrefix(rel, "..") {
			errs = append(errs, fmt.Errorf("%s: outside the data directory", p))
			continue
		}
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !fi.Mode().IsRegular() {
			errs = append(errs, fmt.Errorf("%s: not a regular file", filepath.Base(p)))
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		freed += fi.Size()
	}
	return freed, errors.Join(errs...)
}
