package geodata

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Message code a removal reports in the run when a file could not be
// deleted (the area is removed all the same).
const MessageSourceFileKept = "geodata.source_remove.file_kept"

// osmRemove removes the area's map data: its rows in the OSM tables (rows
// shared with other areas stay) and its import record. It runs without a
// disk check and with the disk guard paused (the reconciler), so that it can
// free a full disk.
func (s *steps) osmRemove(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	if s.cfg.Pipeline == nil {
		return StepResult{}, unavailable(StepOSMRemove, "OSM pipeline")
	}
	if err := s.cfg.Pipeline.ClearRegionData(ctx, a.ID); err != nil {
		if ctx.Err() != nil {
			return StepResult{}, stopped(ctx)
		}
		return StepResult{}, &StepError{Code: CodeOSMRemoveFailed, Message: err.Error(), Err: err}
	}
	// The rows are gone: record the rest also when the run is being stopped.
	rctx, cancel := recordContext(ctx)
	defer cancel()
	if _, err := s.cfg.DB.Exec(rctx, `DELETE FROM osm_import_regions WHERE region_id = $1`, a.ID); err != nil {
		return StepResult{Wrote: true}, &StepError{Code: CodeOSMRemoveFailed, Message: "delete import record: " + err.Error(), Err: err}
	}
	if s.cfg.OSMRemoved != nil {
		s.cfg.OSMRemoved()
	}
	s.reload(rctx, ReloadOSM)
	slog.Info("geodata: map data of area removed", "area", a.ID)
	return StepResult{Wrote: true}, nil
}

// sourceRemove deletes the source files of the area that no other area
// lists (checked now, in the run): the file, its filtered copy and what an
// interrupted fetch left beside it. The source row goes back to known and
// keeps its size for later plans. A file that cannot be deleted is reported
// in the run; its row stays as it is and the step succeeds.
func (s *steps) sourceRemove(ctx context.Context, in StepInput) (StepResult, error) {
	a := in.Area
	rep := in.Reporter
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	res := StepResult{}
	for _, id := range a.SourceIDs {
		var shared bool
		if err := s.cfg.DB.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM geo_areas WHERE id <> $1 AND $2 = ANY(source_ids))`, a.ID, id).Scan(&shared); err != nil {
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
	return res, nil
}

// sourceFilePaths returns the files that belong to a source file: the file,
// its filtered copy, its part file and its patch output.
func sourceFilePaths(path string) []string {
	stem := strings.TrimSuffix(path, ".osm.pbf")
	return []string{path, stem + "-filtered.osm.pbf", osm.PartPath(path), stem + "-patched.osm.pbf"}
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
