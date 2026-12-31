package coverage

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"

	"github.com/paulmach/orb"
)

// ErrNotLoaded is returned by Reloadable when no coverage directory exists.
var ErrNotLoaded = errors.New("coverage: grids not loaded")

// Reloadable is a stable handle on the coverage grids that can be loaded and
// re-opened while the process runs. Holders keep one *Reloadable for the life
// of the process; Reload swaps the reader behind it.
//
// Without a coverage directory the handle is not loaded: lookups return zero
// results (SampleWay, PreloadTile), ErrNotLoaded (LoadLayer,
// SamplePointByLayer, ValueAt), false (HasTile) or "" (BuildTimestamp). Check
// Loaded where zero weights would be wrong.
//
// Reloadable implements CoverageReader. All methods are safe for concurrent
// use.
type Reloadable struct {
	baseDir     string
	maxMappings int

	mu  sync.Mutex // serialises Reload
	cur atomic.Pointer[DiskCoverageReader]
}

// NewReloadable returns a handle on baseDir and loads it when the directory
// exists.
func NewReloadable(baseDir string, maxMappings int) *Reloadable {
	w := &Reloadable{baseDir: baseDir, maxMappings: maxMappings}
	_, _ = w.Reload()
	return w
}

// Reload makes the handle show the grids on disk now: it creates the reader
// when the directory appeared, drops all mappings of an existing reader so
// replaced files are mapped anew, and unloads the handle when the directory
// is gone. Returns whether the handle is loaded afterwards.
func (w *Reloadable) Reload() (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	info, err := os.Stat(w.baseDir)
	exists := err == nil && info.IsDir()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return w.cur.Load() != nil, err
	}
	cur := w.cur.Load()
	switch {
	case !exists:
		if cur != nil {
			w.cur.Store(nil)
			cur.Reset()
		}
		return false, nil
	case cur == nil:
		r, err := NewDiskCoverageReader(w.baseDir, w.maxMappings)
		if err != nil {
			return false, err
		}
		w.cur.Store(r)
	default:
		cur.Reset()
	}
	return true, nil
}

// Loaded reports whether the coverage directory existed at the last load.
func (w *Reloadable) Loaded() bool { return w.cur.Load() != nil }

// Reader returns the current reader, nil when not loaded. Do not keep it
// across requests: Reload may replace it.
func (w *Reloadable) Reader() *DiskCoverageReader { return w.cur.Load() }

// BaseDir returns the coverage directory.
func (w *Reloadable) BaseDir() string { return w.baseDir }

// SampleWay implements CoverageReader.
func (w *Reloadable) SampleWay(geom orb.LineString) CoverageResult {
	if r := w.cur.Load(); r != nil {
		return r.SampleWay(geom)
	}
	return CoverageResult{}
}

// PreloadTile implements CoverageReader.
func (w *Reloadable) PreloadTile(ctx context.Context, tileID uint32) error {
	if r := w.cur.Load(); r != nil {
		return r.PreloadTile(ctx, tileID)
	}
	return nil
}

// SamplePointByLayer samples one layer at a point.
func (w *Reloadable) SamplePointByLayer(ctx context.Context, layer string, lat, lon float64) (uint8, error) {
	if r := w.cur.Load(); r != nil {
		return r.SamplePointByLayer(ctx, layer, lat, lon)
	}
	return 0, ErrNotLoaded
}

// ValueAt returns the value of the forest or the protected layer at a point,
// or an error that says why there is none: ErrNotLoaded without a coverage
// directory, otherwise as DiskCoverageReader.ValueAt.
func (w *Reloadable) ValueAt(layer string, lat, lon float64) (uint8, error) {
	if r := w.cur.Load(); r != nil {
		return r.ValueAt(layer, lat, lon)
	}
	return 0, ErrNotLoaded
}

// HasTile reports whether the file of a layer and tile exists.
func (w *Reloadable) HasTile(layer string, tileID uint32) bool {
	if r := w.cur.Load(); r != nil {
		return r.HasTile(layer, tileID)
	}
	return false
}

// LoadLayer maps the grid of a layer and tile.
func (w *Reloadable) LoadLayer(layer string, tileID uint32) (*MappedGrid, error) {
	if r := w.cur.Load(); r != nil {
		return r.LoadLayer(layer, tileID)
	}
	return nil, ErrNotLoaded
}

// BuildTimestamp returns the build timestamp ("" when not loaded or unknown).
func (w *Reloadable) BuildTimestamp() string {
	if r := w.cur.Load(); r != nil {
		return r.BuildTimestamp()
	}
	return ""
}

// Close unmaps the current reader's mappings (shutdown).
func (w *Reloadable) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.cur.Swap(nil); r != nil {
		r.Close()
	}
}

var _ CoverageReader = (*Reloadable)(nil)
