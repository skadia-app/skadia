package osm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/fileutil"
)

// A change of the lookup version makes every installed segment unreadable
// for the router. What is replaced on that occasion is kept, so that an
// operator can go back to the previous release together with its data:
//
//	<segments>/rollback-<version>/<tile>.rd5   replaced segments
//	<profiles>/lookups.dat.rollback-<version>  the replaced lookup table
//	                                           (config/brouter/install-profiles.sh;
//	                                           further ones end in .2, .3, …)
//
// RemoveRollback deletes both after a while. Only files with the name of a
// tile are moved there and deleted.
const (
	segmentRollbackPrefix = "rollback-"
	lookupsRollbackPrefix = LookupsFile + ".rollback-"
	// rollbackUnknown stands for the version of a file that names none.
	rollbackUnknown = "unknown"
)

// SegmentRollbackDir returns the directory in segmentsDir that keeps the
// replaced segments of a format version.
func SegmentRollbackDir(segmentsDir string, version int) string {
	return filepath.Join(segmentsDir, segmentRollbackPrefix+strconv.Itoa(version))
}

// installSegmentFile renames newPath to outPath under the lock of the tile
// when the segment at outPath is still before, the state the writer decided
// on; otherwise it returns ErrSegmentChanged. A segment there of another
// format version is kept for a rollback first; when that fails, it stays in
// place and the error is returned.
func installSegmentFile(ctx context.Context, newPath, outPath string, before segmentState) error {
	version, err := SegmentFileVersion(newPath)
	if err != nil {
		return err
	}
	unlock, err := lockSegment(ctx, filepath.Dir(outPath), strings.TrimSuffix(filepath.Base(outPath), ".rd5"))
	if err != nil {
		return err
	}
	defer unlock()
	now, err := statSegment(outPath)
	if err != nil {
		return err
	}
	if !now.same(before) {
		return ErrSegmentChanged
	}
	if err := keepOtherVersion(outPath, version); err != nil {
		return err
	}
	return os.Rename(newPath, outPath)
}

// SetAsideSegment moves the segment of tile out of segmentsDir into the
// rollback directory of its format version (a damaged file: of version
// "unknown") when a router with lookup version want cannot read it. It
// reports whether it did. A tile kept there earlier stays and the file is
// only removed. Nothing happens to a missing file, to a readable one, which
// may have replaced the unreadable one meanwhile, and with an error to one
// that cannot be read at the moment, because it may be fine. It works under
// the lock of the tile.
func SetAsideSegment(ctx context.Context, segmentsDir, tile string, want int) (bool, error) {
	if _, _, ok := ParseBRouterTileID(tile); !ok {
		return false, fmt.Errorf("set segment aside: invalid tile %q", tile)
	}
	unlock, err := lockSegment(ctx, segmentsDir, tile)
	if err != nil {
		return false, fmt.Errorf("set segment aside: %w", err)
	}
	defer unlock()
	return setAsideSegment(segmentsDir, tile, want)
}

// setAsideSegment is SetAsideSegment for a caller that holds the lock.
func setAsideSegment(segmentsDir, tile string, want int) (bool, error) {
	path := filepath.Join(segmentsDir, tile+".rd5")
	dir := filepath.Join(segmentsDir, segmentRollbackPrefix+rollbackUnknown)
	version, err := SegmentFileVersion(path)
	switch {
	case err == nil && version == want:
		return false, nil
	case err == nil:
		dir = SegmentRollbackDir(segmentsDir, version)
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Lstat(path); err != nil {
			return false, nil
		}
		dir = "" // a symbolic link to nowhere: nothing to keep
	case !IsDamagedSegment(err):
		return false, fmt.Errorf("set segment aside: %w", err)
	}
	if dir != "" {
		if err := keepIn(dir, path); err != nil {
			return false, fmt.Errorf("set segment aside: %w", err)
		}
	}
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("set segment aside: %w", err)
	}
	return true, nil
}

// OtherSegmentVersion returns the format version of the segment at path and
// whether it differs from want, so that replacing or removing the file loses
// something to go back to. That is not the case without a file and for a
// damaged one. With an error the file cannot be read at the moment: it may be
// fine and must stay.
func OtherSegmentVersion(path string, want int) (version int, other bool, err error) {
	version, err = SegmentFileVersion(path)
	switch {
	case err == nil:
		return version, version != want, nil
	case errors.Is(err, fs.ErrNotExist) || IsDamagedSegment(err):
		return 0, false, nil
	}
	return 0, false, err
}

// RemoveSegment removes the segment of tile in dir under the lock of the
// tile, whoever wrote it: its callers decided that the cell needs no segment.
// It returns the bytes freed and whether there was a segment. With a
// lookup version want above 0, a segment of another format version is set
// aside for a rollback instead and frees nothing, and one that cannot be read
// at the moment stays with an error; with want 0 any segment is removed. An
// entry that is not a regular file stays with an error.
func RemoveSegment(ctx context.Context, dir, tile string, want int) (freed int64, removed bool, err error) {
	if _, _, ok := ParseBRouterTileID(tile); !ok {
		return 0, false, fmt.Errorf("remove segment: invalid tile %q", tile)
	}
	path := filepath.Join(dir, tile+".rd5")
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil // nothing to do, and no lock file for it
	}
	unlock, err := lockSegment(ctx, dir, tile)
	if err != nil {
		return 0, false, fmt.Errorf("remove segment: %w", err)
	}
	defer unlock()
	if want > 0 {
		_, other, err := OtherSegmentVersion(path, want)
		if err != nil {
			return 0, false, err
		}
		if other {
			moved, err := setAsideSegment(dir, tile, want)
			return 0, moved, err
		}
	}
	freed, err = fileutil.RemoveRegular(path, filepath.Base(path))
	return freed, err == nil, err
}

// keepOtherVersion adds the segment at path to the rollback directory of its
// format version when that version differs from want; the file at path stays.
// With an error it must not be replaced.
func keepOtherVersion(path string, want int) error {
	version, other, err := OtherSegmentVersion(path, want)
	if err != nil {
		return fmt.Errorf("keep replaced segment: %w", err)
	}
	if !other {
		return nil
	}
	if err := keepIn(SegmentRollbackDir(filepath.Dir(path), version), path); err != nil {
		return fmt.Errorf("keep replaced segment: %w", err)
	}
	return nil
}

// keepIn adds the file at path to dir. A file kept there earlier is not
// replaced: it belongs to the set that worked together.
func keepIn(dir, path string) error {
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(dir, filepath.Base(path))
	if err := os.Link(path, dst); err == nil || errors.Is(err, fs.ErrExist) {
		return nil
	}
	return copyFile(path, dst) // the file system has no hard links
}

// copyFile copies src to dst through a temporary file next to dst.
func copyFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = out.Chmod(0o644); err == nil {
		_, err = io.Copy(out, in)
	}
	if err == nil {
		err = out.Sync() // the caller removes the original
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// rollbackVersion returns the version in a rollback name with the prefix,
// without the number of a further copy (rollback-10.2).
func rollbackVersion(name, prefix string) (string, bool) {
	v, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return "", false
	}
	v, copyNo, further := strings.Cut(v, ".")
	if n, err := strconv.Atoi(copyNo); further && (err != nil || n < 2) {
		return "", false
	}
	if n, err := strconv.Atoi(v); (err != nil || n <= 0) && v != rollbackUnknown {
		return "", false
	}
	return v, true
}

// rollbackSet is what is kept of one format version.
type rollbackSet struct {
	dir     string    // the directory of the segments; "" without one
	lookups []string  // the lookup tables
	newest  time.Time // when something was added last
}

// collectRollback adds the rollback entries of dir with the name prefix to
// sets, by version: the segment directories (segments) or the lookup tables.
// A missing dir has none.
func collectRollback(sets map[string]*rollbackSet, dir, prefix string, segments bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		v, ok := rollbackVersion(e.Name(), prefix)
		if segments {
			ok = ok && e.IsDir() && e.Name() == prefix+v // only lookup tables have further copies
		} else {
			ok = ok && e.Type().IsRegular()
		}
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		s := sets[v]
		if s == nil {
			s = &rollbackSet{}
			sets[v] = s
		}
		if path := filepath.Join(dir, e.Name()); segments {
			s.dir = path
		} else {
			s.lookups = append(s.lookups, path)
		}
		if info.ModTime().After(s.newest) {
			s.newest = info.ModTime()
		}
	}
	return nil
}

// remove deletes the kept segments except those of the tiles in keep, copies
// a killed process left unfinished and, without tiles in keep, the lookup
// tables. The directory goes when nothing is left in it; otherwise it keeps
// its time, so that the rest does not start a new period. It reports whether
// it deleted a file.
func (s *rollbackSet) remove(keep []string) (bool, error) {
	var paths []string
	if s.dir != "" {
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			return false, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			tile, ok := segmentFileTile(e.Name())
			if (ok && !slices.Contains(keep, tile)) || isUnfinishedCopy(e.Name()) {
				paths = append(paths, filepath.Join(s.dir, e.Name()))
			}
		}
	}
	if len(keep) == 0 {
		paths = append(paths, s.lookups...)
	}
	var (
		removed bool
		errs    []error
	)
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = true
	}
	if s.dir != "" {
		if left, err := os.ReadDir(s.dir); err == nil && len(left) == 0 {
			errs = append(errs, os.Remove(s.dir))
		} else if removed {
			errs = append(errs, os.Chtimes(s.dir, s.newest, s.newest))
		}
	}
	return removed, errors.Join(errs...)
}

// isUnfinishedCopy reports whether name is one copyFile gives the temporary
// file of a segment.
func isUnfinishedCopy(name string) bool {
	base, ok := strings.CutSuffix(name, ".tmp")
	if !ok {
		return false
	}
	_, ok = segmentFileTile(strings.TrimSuffix(base, filepath.Ext(base)))
	return ok
}

// RemoveRollback deletes the segments and lookup tables kept for a rollback
// once nothing was added to the set of their version since before, and
// returns the versions it deleted files of. The segments of the tiles in
// keep, which the router still cannot read, stay, and with them every lookup
// table. Nothing else in the directories is touched.
func RemoveRollback(segmentsDir, profilesDir string, before time.Time, keep []string) ([]string, error) {
	sets := map[string]*rollbackSet{}
	if err := errors.Join(
		collectRollback(sets, segmentsDir, segmentRollbackPrefix, true),
		collectRollback(sets, profilesDir, lookupsRollbackPrefix, false),
	); err != nil {
		return nil, fmt.Errorf("list rollback files: %w", err)
	}
	var (
		versions []string
		errs     []error
	)
	for v, s := range sets {
		if !s.newest.Before(before) {
			continue
		}
		removed, err := s.remove(keep)
		if removed {
			versions = append(versions, v)
		}
		errs = append(errs, err)
	}
	return versions, errors.Join(errs...)
}
