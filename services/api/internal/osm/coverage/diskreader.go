package coverage

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/paulmach/orb"
	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// MappedGrid holds an mmap'd FCOV grid with exported accessors for the tile server.
type MappedGrid struct {
	header  FCOVHeader
	data    []byte
	cleanup func()
	rows    int
	cols    int
	resM    float64
	bound   orb.Bound
	latStep float64
	lonStep float64
}

func (m *MappedGrid) Bound() orb.Bound { return m.bound }
func (m *MappedGrid) Rows() int        { return m.rows }
func (m *MappedGrid) Cols() int        { return m.cols }
func (m *MappedGrid) ResM() float64    { return m.resM }
func (m *MappedGrid) Data() []byte     { return m.data }

type layerTileKey struct {
	layer  string
	tileID uint32
}

type lruEntry struct {
	key  layerTileKey
	grid *MappedGrid
	elem *list.Element
}

// DiskCoverageReader maps FCOV files on demand and keeps at most maxMapped
// of them mapped (LRU).
//
// Callers use a *MappedGrid returned by LoadLayer (or internally) after the
// reader's lock is released. A mapping that leaves the cache (eviction,
// Reset) is therefore unmapped only after retireDelay, long after any
// request that may still read it has finished.
type DiskCoverageReader struct {
	baseDir     string
	maxMapped   int
	retireDelay time.Duration
	mu          sync.RWMutex
	mappings    map[layerTileKey]*lruEntry
	lruList     *list.List
}

// defaultRetireDelay is how long a mapping that left the cache stays mapped.
const defaultRetireDelay = time.Minute

func NewDiskCoverageReader(baseDir string, maxMappings int) (*DiskCoverageReader, error) {
	if maxMappings <= 0 {
		maxMappings = 256
	}
	return &DiskCoverageReader{
		baseDir:     baseDir,
		maxMapped:   maxMappings,
		retireDelay: defaultRetireDelay,
		mappings:    make(map[layerTileKey]*lruEntry),
		lruList:     list.New(),
	}, nil
}

// retire unmaps g after the retire delay.
func (r *DiskCoverageReader) retire(g *MappedGrid) {
	time.AfterFunc(r.retireDelay, g.cleanup)
}

// Reset drops every mapping, so the next access maps the files as they are
// on disk now. Needed after a build: files are replaced by rename, and a
// mapping keeps showing the replaced file. Mappings are unmapped after the
// retire delay; Reset never blocks on readers.
func (r *DiskCoverageReader) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.mappings {
		r.retire(e.grid)
	}
	r.mappings = make(map[layerTileKey]*lruEntry)
	r.lruList.Init()
}

// BaseDir returns the directory the reader maps files from.
func (r *DiskCoverageReader) BaseDir() string { return r.baseDir }

// Close unmaps every mapping at once. Only for shutdown and tests: a grid
// still in use by a caller must not be read after Close.
func (r *DiskCoverageReader) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.mappings {
		e.grid.cleanup()
	}
	r.mappings = make(map[layerTileKey]*lruEntry)
	r.lruList.Init()
}

var validCoverageLayers = func() map[string]bool {
	m := make(map[string]bool, len(allVisLayers)+len(internalTrafficLayers))
	for _, l := range allVisLayers {
		m[l] = true
	}
	for _, l := range internalTrafficLayers {
		m[l] = true
	}
	return m
}()

func isValidCoverageLayer(layer string) bool {
	return validCoverageLayers[layer]
}

// tileRelPath returns the validated relative path for a layer/tile inside baseDir.
func tileRelPath(layer string, tileID uint32) (string, error) {
	if !isValidCoverageLayer(layer) {
		return "", fmt.Errorf("coverage: invalid layer %q", layer)
	}
	bbox := graphpkg.TileBBox(tileID)
	core := orb.Bound{
		Min: orb.Point{bbox[1], bbox[0]},
		Max: orb.Point{bbox[3], bbox[2]},
	}
	return filepath.Join(layer, tileFilename(core)), nil
}

// loadGrid mmap's a single layer/tile combination. Caller must hold write lock.
func (r *DiskCoverageReader) loadGrid(layer string, tileID uint32) (*MappedGrid, error) {
	relPath, err := tileRelPath(layer, tileID)
	if err != nil {
		return nil, err
	}
	key := layerTileKey{layer, tileID}
	if e, ok := r.mappings[key]; ok {
		r.lruList.MoveToBack(e.elem)
		return e.grid, nil
	}

	// Evict oldest entries until under limit.
	for len(r.mappings) >= r.maxMapped && r.lruList.Len() > 0 {
		oldest := r.lruList.Front()
		entry := oldest.Value.(*lruEntry)
		r.retire(entry.grid)
		r.lruList.Remove(oldest)
		delete(r.mappings, entry.key)
	}

	root, err := os.OpenRoot(r.baseDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	header, data, cleanup, err := MmapFCOVFromRoot(root, relPath)
	if err != nil {
		return nil, err
	}

	m := &MappedGrid{
		header:  header,
		data:    data,
		cleanup: cleanup,
		rows:    int(header.Rows),
		cols:    int(header.Cols),
		resM:    float64(header.ResM),
		bound: orb.Bound{
			Min: orb.Point{float64(header.MinLon), float64(header.MinLat)},
			Max: orb.Point{float64(header.MaxLon), float64(header.MaxLat)},
		},
		latStep: (float64(header.MaxLat) - float64(header.MinLat)) / float64(header.Rows),
		lonStep: (float64(header.MaxLon) - float64(header.MinLon)) / float64(header.Cols),
	}

	entry := &lruEntry{key: key, grid: m}
	entry.elem = r.lruList.PushBack(entry)
	r.mappings[key] = entry
	return m, nil
}

// getGrid retrieves or loads a grid. The fast path (cache hit) promotes under
// write lock and re-checks existence to handle concurrent eviction (Fix #5).
func (r *DiskCoverageReader) getGrid(layer string, tileID uint32) (*MappedGrid, error) {
	key := layerTileKey{layer, tileID}

	r.mu.RLock()
	_, ok := r.mappings[key]
	r.mu.RUnlock()
	if ok {
		// Promote to most-recently-used under write lock.
		// Re-check existence: entry may have been evicted between RUnlock and Lock.
		r.mu.Lock()
		if e2, stillExists := r.mappings[key]; stillExists {
			r.lruList.MoveToBack(e2.elem)
			r.mu.Unlock()
			return e2.grid, nil
		}
		// Was evicted — reload under the write lock we already hold.
		m, err := r.loadGrid(layer, tileID)
		r.mu.Unlock()
		return m, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loadGrid(layer, tileID)
}

func (m *MappedGrid) samplePoint(lat, lon float64) uint8 {
	if lat < float64(m.header.MinLat) || lat >= float64(m.header.MaxLat) ||
		lon < float64(m.header.MinLon) || lon >= float64(m.header.MaxLon) {
		return OutOfBounds
	}
	row := int((lat - float64(m.header.MinLat)) / m.latStep)
	col := int((lon - float64(m.header.MinLon)) / m.lonStep)
	if row < 0 || row >= m.rows || col < 0 || col >= m.cols {
		return OutOfBounds
	}
	return m.data[row*m.cols+col]
}

var apiLayerToInternal = map[string]string{
	"populate":   "_traffic_populate",
	"industrial": "_traffic_industrial",
	"mw_density": "_traffic_mw_density",
	"hw_density": "_traffic_hw_density",
}

func (r *DiskCoverageReader) SamplePointByLayer(ctx context.Context, layer string, lat, lon float64) (uint8, error) {
	if mapped, ok := apiLayerToInternal[layer]; ok {
		layer = mapped
	}
	tileID := graphpkg.TileIDFromCoord(lat, lon)
	m, err := r.getGrid(layer, tileID)
	if err != nil {
		return 0, err
	}
	v := m.samplePoint(lat, lon)
	if v == OutOfBounds {
		return 0, nil
	}
	return v, nil
}

func (r *DiskCoverageReader) HasTile(layer string, tileID uint32) bool {
	relPath, err := tileRelPath(layer, tileID)
	if err != nil {
		return false
	}
	root, err := os.OpenRoot(r.baseDir)
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Stat(relPath)
	return err == nil
}

func (r *DiskCoverageReader) LoadLayer(layer string, tileID uint32) (*MappedGrid, error) {
	return r.getGrid(layer, tileID)
}

func (r *DiskCoverageReader) PreloadTile(ctx context.Context, tileID uint32) error {
	layers := slices.Concat(allVisLayers, internalTrafficLayers)
	var loaded, missing int
	for _, layer := range layers {
		if _, err := r.getGrid(layer, tileID); err != nil {
			missing++
		} else {
			loaded++
		}
	}
	if loaded > 0 && missing > 0 {
		slog.Debug("preload: partial tile", "tileID", tileID, "loaded", loaded, "missing", missing)
	}
	return nil
}

func (m *MappedGrid) sampleLine(geom orb.LineString, intervalM float64) []uint8 {
	// Wrap mmap'd data in a temporary CoverageGrid to reuse SampleLine algorithm.
	// SAFETY: This temporary CoverageGrid wraps mmap'd data owned by the
	// DiskCoverageReader LRU cache. Never call Release() on it.
	g := &CoverageGrid{
		Bound:   m.bound,
		Rows:    m.rows,
		Cols:    m.cols,
		ResM:    m.resM,
		LatStep: m.latStep,
		LonStep: m.lonStep,
		Data:    m.data,
	}
	result := g.SampleLine(geom, intervalM)
	// Nil out Data to prevent accidental Release() from returning mmap'd
	// memory to the pool.
	g.Data = nil
	return result
}

func (r *DiskCoverageReader) SampleWay(geom orb.LineString) CoverageResult {
	if len(geom) < 2 {
		return CoverageResult{}
	}

	mid := geom[len(geom)/2]
	tileID := graphpkg.TileIDFromCoord(mid[1], mid[0])

	sample := func(layer string, interval float64) []uint8 {
		m, err := r.getGrid(layer, tileID)
		if err != nil {
			return nil
		}
		return m.sampleLine(geom, interval)
	}

	result := CoverageResult{
		ForestPct:      PctNonZero(sample(LayerForest, 25)),
		ProtectedArea:  WeightedAvg(sample(LayerProtected, 50)),
		LanduseClass:   Mode(sample(LayerLanduse, 50)),
		NoiseScore:     min(100, MaxVal(sample(LayerNoise, 50))*100/255),
		Urbanization:   WeightedAvg(sample(LayerUrbanization, 50)),
		RiverProximity: WeightedAvg(sample(LayerRiverProximity, 25)),
		Water:          anyNonZero(sample(LayerWater, 25)),
	}

	sampleMid := func(layer string) float64 {
		m, err := r.getGrid(layer, tileID)
		if err != nil {
			return 0
		}
		v := m.samplePoint(mid[1], mid[0])
		if v == OutOfBounds {
			return 0
		}
		return float64(v)
	}

	result.TrafficPopulate = sampleMid("_traffic_populate")
	result.TrafficIndustrial = sampleMid("_traffic_industrial")
	result.TrafficMWDensity = sampleMid("_traffic_mw_density")
	result.TrafficHWDensity = sampleMid("_traffic_hw_density")

	return result
}

// BuildTimestamp returns the build timestamp as a Unix epoch string.
// The file is read on every call (sub-µs via OS pagecache) so that
// a coverage rebuild is reflected immediately without restarting.
func (r *DiskCoverageReader) BuildTimestamp() string {
	ts, err := ReadBuildTimestamp(r.baseDir)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d", ts.Unix())
}
