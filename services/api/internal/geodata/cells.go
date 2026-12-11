package geodata

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
)

// CellKind is a kind of file on the geodata grids (geo_artifacts.kind).
type CellKind string

const (
	KindDEMCell          CellKind = "dem_cell"          // 1° elevation cell, HGT name (N47E011)
	KindBRouterSegment   CellKind = "brouter_segment"   // 5° routing segment, file stem (E10_N45)
	KindRoutingTile      CellKind = "routing_tile"      // 1° routing tile, <lat>_<lon>
	KindCoverageTile     CellKind = "coverage_tile"     // 1° coverage cell (all layers), <lat>_<lon>
	KindRoutingLandmarks CellKind = "routing_landmarks" // landmark data over all tiles, single cell "global"
)

// AllCellKinds lists every kind in a stable order.
var AllCellKinds = []CellKind{KindDEMCell, KindBRouterSegment, KindRoutingTile, KindCoverageTile, KindRoutingLandmarks}

// LandmarksCell is the id of the single routing_landmarks cell.
const LandmarksCell = "global"

// Valid reports whether k is a known kind.
func (k CellKind) Valid() bool {
	switch k {
	case KindDEMCell, KindBRouterSegment, KindRoutingTile, KindCoverageTile, KindRoutingLandmarks:
		return true
	}
	return false
}

// StepDegrees is the edge length of the kind's cells in degrees; 0 for the
// kind without a grid (routing_landmarks).
func (k CellKind) StepDegrees() int {
	switch k {
	case KindDEMCell, KindRoutingTile, KindCoverageTile:
		return 1
	case KindBRouterSegment:
		return 5
	}
	return 0
}

// Cell is one cell of a grid, named by its south-west corner in whole
// degrees. Segment corners are multiples of 5. A routing_landmarks cell has
// no corner.
type Cell struct {
	Kind CellKind
	Lat  int
	Lon  int
}

// ID returns the cell id stored in geo_artifacts.cell.
func (c Cell) ID() string {
	switch c.Kind {
	case KindDEMCell:
		latP, lat := hemi(c.Lat, 'N', 'S')
		lonP, lon := hemi(c.Lon, 'E', 'W')
		return fmt.Sprintf("%c%02d%c%03d", latP, lat, lonP, lon)
	case KindRoutingTile, KindCoverageTile:
		return strconv.Itoa(c.Lat) + "_" + strconv.Itoa(c.Lon)
	case KindBRouterSegment:
		lonP, lon := hemi(c.Lon, 'E', 'W')
		latP, lat := hemi(c.Lat, 'N', 'S')
		return fmt.Sprintf("%c%d_%c%d", lonP, lon, latP, lat)
	case KindRoutingLandmarks:
		return LandmarksCell
	}
	return ""
}

// FileName returns the cell's file name inside its kind's directory (for
// coverage: inside each layer directory). Built from the parsed components,
// never from input text. The landmarks cell has no file of its own.
func (c Cell) FileName() (string, bool) {
	switch c.Kind {
	case KindDEMCell:
		return c.ID() + ".hgt", true
	case KindRoutingTile:
		return "tile_" + c.ID() + ".bin", true
	case KindCoverageTile:
		return c.ID() + ".bin", true
	case KindBRouterSegment:
		return c.ID() + ".rd5", true
	}
	return "", false
}

// BBox returns the area the cell covers. Empty for routing_landmarks.
func (c Cell) BBox() BBox {
	s := float64(c.Kind.StepDegrees())
	return BBox{MinLon: float64(c.Lon), MinLat: float64(c.Lat), MaxLon: float64(c.Lon) + s, MaxLat: float64(c.Lat) + s}
}

func hemi(v int, pos, neg rune) (rune, int) {
	if v < 0 {
		return neg, -v
	}
	return pos, v
}

var (
	demCellRe = regexp.MustCompile(`^([NS])(\d{2})([EW])(\d{3})$`)
	tileRe    = regexp.MustCompile(`^(-?\d{1,2})_(-?\d{1,3})$`)
	segmentRe = regexp.MustCompile(`^([EW])(\d{1,3})_([NS])(\d{1,2})$`)
)

// ParseCell parses a cell id of the given kind. Only the canonical form ID
// returns is accepted (no "S00", "-0_5" or "07_5"), and the corner must lie
// on the kind's grid inside the coordinate range.
func ParseCell(kind CellKind, id string) (Cell, error) {
	c := Cell{Kind: kind}
	switch kind {
	case KindDEMCell:
		m := demCellRe.FindStringSubmatch(id)
		if m == nil {
			return Cell{}, fmt.Errorf("invalid %s id %q", kind, id)
		}
		c.Lat = signed(m[1] == "S", m[2])
		c.Lon = signed(m[3] == "W", m[4])
	case KindRoutingTile, KindCoverageTile:
		m := tileRe.FindStringSubmatch(id)
		if m == nil {
			return Cell{}, fmt.Errorf("invalid %s id %q", kind, id)
		}
		c.Lat, _ = strconv.Atoi(m[1])
		c.Lon, _ = strconv.Atoi(m[2])
	case KindBRouterSegment:
		m := segmentRe.FindStringSubmatch(id)
		if m == nil {
			return Cell{}, fmt.Errorf("invalid %s id %q", kind, id)
		}
		c.Lon = signed(m[1] == "W", m[2])
		c.Lat = signed(m[3] == "S", m[4])
	case KindRoutingLandmarks:
		if id != LandmarksCell {
			return Cell{}, fmt.Errorf("invalid %s id %q", kind, id)
		}
		return c, nil
	default:
		return Cell{}, fmt.Errorf("unknown cell kind %q", kind)
	}
	step := kind.StepDegrees()
	if c.Lat < -90 || c.Lat > 90-step || c.Lon < -180 || c.Lon > 180-step ||
		c.Lat%step != 0 || c.Lon%step != 0 || c.ID() != id {
		return Cell{}, fmt.Errorf("invalid %s id %q", kind, id)
	}
	return c, nil
}

func signed(neg bool, digits string) int {
	n, _ := strconv.Atoi(digits)
	if neg {
		return -n
	}
	return n
}

// CellsFor returns the desired cells of kind for b: every cell whose
// interior intersects the box (cellMin < bboxMax and cellMax > bboxMin),
// i.e. floor(min) … ceil(max)−1 per axis on the kind's grid, with
// longitudes clamped to −180 … 180−step and latitudes to −90 … 90−step.
// Ordered by latitude, then longitude. routing_landmarks has the single
// cell "global" for every non-empty box.
func CellsFor(kind CellKind, b BBox) []Cell {
	if kind == KindRoutingLandmarks {
		if b.MinLon < b.MaxLon && b.MinLat < b.MaxLat {
			return []Cell{{Kind: kind}}
		}
		return nil
	}
	step := kind.StepDegrees()
	if step == 0 {
		return nil
	}
	latLo, latHi, ok := gridRange(b.MinLat, b.MaxLat, step, -90, 90)
	if !ok {
		return nil
	}
	lonLo, lonHi, ok := gridRange(b.MinLon, b.MaxLon, step, -180, 180)
	if !ok {
		return nil
	}
	cells := make([]Cell, 0, ((latHi-latLo)/step+1)*((lonHi-lonLo)/step+1))
	for lat := latLo; lat <= latHi; lat += step {
		for lon := lonLo; lon <= lonHi; lon += step {
			cells = append(cells, Cell{Kind: kind, Lat: lat, Lon: lon})
		}
	}
	return cells
}

// CellAt returns the cell of kind that contains the point (lon, lat): per
// axis the corner is floor(v/step)·step, so a point on a cell border belongs
// to the cell north or east of it, the cell the routers open for it. The
// north pole and the antimeridian (lat 90, lon 180) fall into the last cell
// of their axis. ok is false for routing_landmarks, an unknown kind, NaN, and
// coordinates outside −180 … 180 / −90 … 90.
func CellAt(kind CellKind, lon, lat float64) (Cell, bool) {
	step := kind.StepDegrees()
	if step == 0 || !(lon >= -180 && lon <= 180) || !(lat >= -90 && lat <= 90) {
		return Cell{}, false
	}
	return Cell{Kind: kind, Lat: gridCorner(lat, step, 90), Lon: gridCorner(lon, step, 180)}, true
}

// gridCorner returns the corner of the cell on a grid of step degrees that
// contains v, at most limit−step.
func gridCorner(v float64, step, limit int) int {
	s := float64(step)
	return int(math.Min(math.Floor(v/s)*s, float64(limit-step)))
}

// gridRange returns the first and last cell corner on a grid of step
// degrees whose cells intersect the open interval (lo, hi), clamped to
// [min, max−step].
func gridRange(lo, hi float64, step int, minV, maxV int) (int, int, bool) {
	if math.IsNaN(lo) || math.IsNaN(hi) || !(lo < hi) {
		return 0, 0, false
	}
	s := float64(step)
	first := math.Floor(lo/s) * s
	last := (math.Ceil(hi/s) - 1) * s
	first = math.Max(first, float64(minV))
	last = math.Min(last, float64(maxV-step))
	if first > last {
		return 0, 0, false
	}
	return int(first), int(last), true
}

// CellIDsFor returns the ids of CellsFor(kind, b).
func CellIDsFor(kind CellKind, b BBox) []string {
	cells := CellsFor(kind, b)
	ids := make([]string, len(cells))
	for i, c := range cells {
		ids[i] = c.ID()
	}
	return ids
}
