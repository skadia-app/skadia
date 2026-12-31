package coverage

import (
	"container/list"
	"context"
	"errors"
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
	cells   *gridCells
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

	header, cells, cleanup, err := mmapFCOVFromRoot(root, relPath)
	if err != nil {
		return nil, err
	}

	m := &MappedGrid{
		header:  header,
		cells:   cells,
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

// cellOf returns the cell of the grid a point lies in, false when the point
// lies outside of the grid.
func (m *MappedGrid) cellOf(lat, lon float64) (row, col int, ok bool) {
	if lat < float64(m.header.MinLat) || lat >= float64(m.header.MaxLat) ||
		lon < float64(m.header.MinLon) || lon >= float64(m.header.MaxLon) {
		return 0, 0, false
	}
	row = int((lat - float64(m.header.MinLat)) / m.latStep)
	col = int((lon - float64(m.header.MinLon)) / m.lonStep)
	if row < 0 || row >= m.rows || col < 0 || col >= m.cols {
		return 0, 0, false
	}
	return row, col, true
}

func (m *MappedGrid) samplePoint(lat, lon float64) uint8 {
	row, col, ok := m.cellOf(lat, lon)
	if !ok {
		return OutOfBounds
	}
	return m.cells.at(row, col)
}

var apiLayerToInternal = map[string]string{
	"populate":   "_traffic_populate",
	"industrial": "_traffic_industrial",
	"mw_density": "_traffic_mw_density",
	"hw_density": "_traffic_hw_density",
}

// cellAt reads the cell of a layer under a point from the file of the tile
// the point belongs to. inGrid is false when the point lies outside of the
// grid of that file.
func (r *DiskCoverageReader) cellAt(layer string, lat, lon float64) (v uint8, inGrid bool, err error) {
	m, err := r.getGrid(layer, graphpkg.TileIDFromCoord(lat, lon))
	if err != nil {
		return 0, false, err
	}
	row, col, ok := m.cellOf(lat, lon)
	if !ok {
		return 0, false, nil
	}
	return m.cells.at(row, col), true, nil
}

// SamplePointByLayer returns the cell value of a layer at a point. A point
// outside of the grid and the cell value 255 give 0, like a cell that holds
// 0; ValueAt tells them apart.
func (r *DiskCoverageReader) SamplePointByLayer(ctx context.Context, layer string, lat, lon float64) (uint8, error) {
	if mapped, ok := apiLayerToInternal[layer]; ok {
		layer = mapped
	}
	v, inGrid, err := r.cellAt(layer, lat, lon)
	if err != nil {
		return 0, err
	}
	if !inGrid || v == OutOfBounds {
		return 0, nil
	}
	return v, nil
}

// ErrOutsideGrid is returned by ValueAt for a point outside of the grid of
// the file chosen for it.
var ErrOutsideGrid = errors.New("coverage: point outside of the grid")

// ErrValueOutOfRange is returned by ValueAt for a cell value the layer does
// not know.
var ErrValueOutOfRange = errors.New("coverage: cell value outside of the range of the layer")

// ValueAt returns the value of the forest or the protected layer at a point:
// 0 or 1 for forest, the protection class 0 to 3 for protected. Without a
// value it returns an error that says why: the file of the tile is missing
// or cannot be read, the point lies outside of its grid (ErrOutsideGrid), or
// the cell holds a value outside of the range of the layer
// (ErrValueOutOfRange), which includes 255. A failed access is not
// remembered; the next call tries the file again.
func (r *DiskCoverageReader) ValueAt(layer string, lat, lon float64) (uint8, error) {
	maxValue, ok := layerMaxValue[layer]
	if !ok {
		return 0, fmt.Errorf("coverage: layer %q has no known value range", layer)
	}
	v, inGrid, err := r.cellAt(layer, lat, lon)
	if err != nil {
		return 0, err
	}
	if !inGrid {
		return 0, ErrOutsideGrid
	}
	if v > maxValue {
		return 0, fmt.Errorf("%w: %d in layer %s", ErrValueOutOfRange, v, layer)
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

// PreloadTile maps the grids of a tile. A layer without a file counts as
// empty; a file that exists but cannot be read is an error, because SampleWay
// would return zeros for it.
func (r *DiskCoverageReader) PreloadTile(ctx context.Context, tileID uint32) error {
	layers := slices.Concat(allVisLayers, internalTrafficLayers)
	var loaded, missing int
	for _, layer := range layers {
		switch _, err := r.getGrid(layer, tileID); {
		case err == nil:
			loaded++
		case errors.Is(err, os.ErrNotExist):
			missing++
		default:
			return fmt.Errorf("coverage: read layer %s of tile %d: %w", layer, tileID, err)
		}
	}
	if loaded > 0 && missing > 0 {
		slog.Debug("preload: partial tile", "tileID", tileID, "loaded", loaded, "missing", missing)
	}
	return nil
}

func (m *MappedGrid) sampleLine(geom orb.LineString, intervalM float64) []uint8 {
	// The geometry of the grid without its cells, which stay in the mapping.
	g := CoverageGrid{
		Bound:   m.bound,
		Rows:    m.rows,
		Cols:    m.cols,
		ResM:    m.resM,
		LatStep: m.latStep,
		LonStep: m.lonStep,
	}
	return sampleLine(geom, intervalM, func(p orb.Point) uint8 {
		row, col := g.PointToCell(p)
		if row < 0 {
			return OutOfBounds
		}
		return m.cells.at(row, col)
	})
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
