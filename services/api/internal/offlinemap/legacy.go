package offlinemap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const (
	// LegacyFileName is the name of the manually placed archive in TILES_DIR.
	LegacyFileName = "basemap.pmtiles"
	// LegacyCheckInterval is how often the router re-checks the legacy file
	// for a changed size or modification time.
	LegacyCheckInterval = 10 * time.Second
)

// LegacyPath returns the path of the legacy archive in tilesDir, or "" when
// no tiles directory is configured.
func LegacyPath(tilesDir string) string {
	if tilesDir == "" {
		return ""
	}
	return filepath.Join(tilesDir, LegacyFileName)
}

// LegacyInfo describes a valid legacy archive.
type LegacyInfo struct {
	Path    string
	Size    int64
	ModTime time.Time
	Header  pmtiles.HeaderV3
}

// ID identifies this content of the legacy file: the archive cache and the
// ETags are keyed by it, so a replaced file never serves cached data of its
// predecessor.
func (l LegacyInfo) ID() string {
	return "legacy:" + strconv.FormatInt(l.ModTime.UnixNano(), 10) + "-" + strconv.FormatInt(l.Size, 10)
}

// Rev is the cache-busting value of the TileJSON tile URL in legacy mode:
// "l<mtime unix nanoseconds>-<size>.<OutputVersion>". The nanoseconds tell
// apart a file replaced within the same second with the same size.
func (l LegacyInfo) Rev() string {
	return "l" + strconv.FormatInt(l.ModTime.UnixNano(), 10) + "-" + strconv.FormatInt(l.Size, 10) + outputSuffix
}

// CheckLegacyFile reports whether path is an archive the router can serve:
// a non-empty regular file with the archive magic, version 3, decodable root
// directory and metadata, vector tiles, and tiles stored gzip-compressed or
// uncompressed. A missing file yields an error wrapping ErrNotFound; any
// other defect an error wrapping ErrInvalidArchive or the I/O error.
func CheckLegacyFile(ctx context.Context, path string) (LegacyInfo, error) {
	if path == "" {
		return LegacyInfo{}, fmt.Errorf("%w: no tiles directory", ErrNotFound)
	}
	st, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LegacyInfo{}, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(path))
		}
		return LegacyInfo{}, err
	}
	if !st.Mode().IsRegular() {
		return LegacyInfo{}, fmt.Errorf("%w: %s is not a regular file", ErrInvalidArchive, filepath.Base(path))
	}
	if st.Size() == 0 {
		return LegacyInfo{}, fmt.Errorf("%w: %s is empty", ErrInvalidArchive, filepath.Base(path))
	}
	obj, err := OpenFile(path)
	if err != nil {
		return LegacyInfo{}, err
	}
	defer obj.Close()
	if obj.Size() != st.Size() {
		return LegacyInfo{}, fmt.Errorf("%w: %s changed while it was checked", ErrInvalidArchive, filepath.Base(path))
	}
	info := LegacyInfo{Path: path, Size: st.Size(), ModTime: st.ModTime()}
	a, err := OpenArchive(ctx, info.ID(), obj)
	if err != nil {
		return LegacyInfo{}, err
	}
	h := a.Header()
	if err := checkServable(h); err != nil {
		return LegacyInfo{}, err
	}
	info.Header = h
	return info, nil
}

// checkServable reports an archive whose tiles the router cannot serve as a
// vector basemap.
func checkServable(h pmtiles.HeaderV3) error {
	if h.TileType != pmtiles.Mvt {
		return fmt.Errorf("%w: tile type %d is not a vector tile", ErrInvalidArchive, h.TileType)
	}
	switch h.TileCompression {
	case pmtiles.Gzip, pmtiles.NoCompression:
		return nil
	default:
		return fmt.Errorf("%w: tile compression %d", ErrInvalidArchive, h.TileCompression)
	}
}

// LegacyArchive reports the valid legacy archive in tilesDir. ok is false
// when there is none or it cannot be served.
func LegacyArchive(ctx context.Context, tilesDir string) (info LegacyInfo, ok bool) {
	info, err := CheckLegacyFile(ctx, LegacyPath(tilesDir))
	return info, err == nil
}

// legacyTracker keeps the state of the legacy file for the router. It looks
// at the file at most once per LegacyCheckInterval and validates it again
// only when its size or modification time changed.
type legacyTracker struct {
	path     string
	interval time.Duration
	now      func() time.Time
	onChange func(old LegacyInfo) // called when a valid file was replaced or removed

	mu        sync.Mutex
	checked   bool
	checkedAt time.Time
	size      int64
	modTime   time.Time
	info      LegacyInfo
	ok        bool
}

func (t *legacyTracker) get(ctx context.Context) (LegacyInfo, bool) {
	if t == nil || t.path == "" {
		return LegacyInfo{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.checked && now.Sub(t.checkedAt) <= t.interval {
		return t.info, t.ok
	}
	t.checked, t.checkedAt = true, now
	st, err := os.Stat(t.path)
	if err == nil && t.ok && st.Size() == t.size && st.ModTime().Equal(t.modTime) {
		return t.info, true
	}
	old, wasOK := t.info, t.ok
	if err != nil {
		t.size, t.modTime = 0, time.Time{}
	} else {
		t.size, t.modTime = st.Size(), st.ModTime()
	}
	t.info, t.ok = LegacyInfo{}, false
	if err == nil {
		// The result is kept for the interval and shared by every request,
		// so a cancelled request must not mark the file invalid.
		if info, cerr := CheckLegacyFile(context.WithoutCancel(ctx), t.path); cerr == nil {
			t.info, t.ok = info, true
		}
	}
	if wasOK && (!t.ok || t.info.ID() != old.ID()) && t.onChange != nil {
		t.onChange(old)
	}
	return t.info, t.ok
}
