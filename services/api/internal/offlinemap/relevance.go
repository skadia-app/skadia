package offlinemap

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/RoaringBitmap/roaring/roaring64"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/clip"
	"github.com/paulmach/orb/planar"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const (
	// MinCellTileZoom is the lowest zoom a cell archive holds.
	MinCellTileZoom = CellZoom + 1
	// MinAreaZoom and MaxAreaZoom bound an offline area's detail level.
	MinAreaZoom = MinCellTileZoom
	MaxAreaZoom = MaxTileZoom
	// MaxLatitude is the latitude limit of the web mercator projection.
	// Geometries are clamped to ±MaxLatitude before any tile cover.
	MaxLatitude = 85.0511287798066

	// antimeridianNudge moves a vertex on longitude 180 just west of it, so
	// it falls into the last tile column instead of one past it.
	antimeridianNudge = 1e-9
	// geomHashDecimals is the precision of coordinates in the canonical
	// geometry hashed into an area's geom_hash.
	geomHashDecimals = 7

	defaultCoverCacheBytes = 128 << 20
	defaultCellsCacheBytes = 8 << 20
)

// ErrInvalidArea is returned for an area that cannot be covered: no polygon
// with an area, coordinates out of range, or a detail level outside
// MinAreaZoom–MaxAreaZoom.
var ErrInvalidArea = errors.New("offlinemap: invalid offline area")

// AreaSpec is one offline area as the builder sees it: its id, the hash of
// its canonical geometry, the geometry (clamped to the projection's latitude
// limit) and its detail level (max zoom). Build it with NewAreaSpec, which
// normalises the geometry and computes GeomHash; the cover caches are keyed by
// GeomHash.
type AreaSpec struct {
	ID       string
	GeomHash string
	Geometry orb.MultiPolygon
	MaxZoom  int
}

// InputRef is one input of a cell as stored with the cell
// (geo_offline_cells.inputs): the area, its geometry hash and its detail.
type InputRef struct {
	AreaID   string `json:"area_id"`
	GeomHash string `json:"geom_hash"`
	MaxZoom  int    `json:"max_zoom"`
}

// CellSpec is a cell with the offline areas whose tile set touches it.
type CellSpec struct {
	Cell   CellID
	Inputs []AreaSpec
}

// ParseAreaGeoJSON parses a GeoJSON polygon or multipolygon (geometry,
// feature or feature collection), such as a catalogue region's polygon.
func ParseAreaGeoJSON(data []byte) (orb.MultiPolygon, error) {
	mp, err := pmtiles.UnmarshalRegion(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidArea, err)
	}
	return mp, nil
}

// BboxGeometry returns the polygon of a drawn rectangle. A box with minLon >
// maxLon crosses the antimeridian and becomes two polygons.
func BboxGeometry(minLon, minLat, maxLon, maxLat float64) (orb.MultiPolygon, error) {
	for _, v := range []float64{minLon, minLat, maxLon, maxLat} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("%w: bbox coordinate %v", ErrInvalidArea, v)
		}
	}
	if minLon < -180 || maxLon > 180 || minLon > 180 || maxLon < -180 ||
		minLat < -90 || maxLat > 90 || minLat >= maxLat || minLon == maxLon {
		return nil, fmt.Errorf("%w: bbox [%v,%v,%v,%v]", ErrInvalidArea, minLon, minLat, maxLon, maxLat)
	}
	f := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	return pmtiles.BboxRegion(strings.Join([]string{f(minLon), f(minLat), f(maxLon), f(maxLat)}, ","))
}

// NewAreaSpec normalises geometry (latitudes clamped to ±MaxLatitude, rings
// without area dropped, a polygon whose outer ring has no area dropped) and
// returns the area with its geom_hash. A geometry that is empty after
// normalisation is ErrInvalidArea: it has no cells.
func NewAreaSpec(id string, geometry orb.MultiPolygon, maxZoom int) (AreaSpec, error) {
	if maxZoom < MinAreaZoom || maxZoom > MaxAreaZoom {
		return AreaSpec{}, fmt.Errorf("%w: detail level %d outside %d-%d", ErrInvalidArea, maxZoom, MinAreaZoom, MaxAreaZoom)
	}
	mp, err := NormalizeGeometry(geometry)
	if err != nil {
		return AreaSpec{}, err
	}
	return AreaSpec{ID: id, GeomHash: GeomHash(mp), Geometry: mp, MaxZoom: maxZoom}, nil
}

// NormalizeGeometry clamps latitudes to ±MaxLatitude and drops rings
// without area (also those that collapsed under the clamp) and polygons
// whose outer ring has none. The input is not modified. Coordinates must be
// finite; longitudes may lie outside ±180 (parts beyond the antimeridian),
// but not beyond ±540.
func NormalizeGeometry(geometry orb.MultiPolygon) (orb.MultiPolygon, error) {
	out := make(orb.MultiPolygon, 0, len(geometry))
	for _, poly := range geometry {
		var np orb.Polygon
		for i, ring := range poly {
			nr := make(orb.Ring, len(ring))
			for j, p := range ring {
				if math.IsNaN(p[0]) || math.IsNaN(p[1]) || math.IsInf(p[0], 0) || math.IsInf(p[1], 0) ||
					p[0] < -540 || p[0] > 540 {
					return nil, fmt.Errorf("%w: coordinate %v", ErrInvalidArea, p)
				}
				nr[j] = orb.Point{p[0], max(-MaxLatitude, min(MaxLatitude, p[1]))}
			}
			if len(nr) < 4 || planar.Area(nr) == 0 {
				if i == 0 {
					break // no outer ring: drop the polygon with its holes
				}
				continue
			}
			np = append(np, nr)
		}
		if len(np) > 0 {
			out = append(out, np)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: no polygon with an area", ErrInvalidArea)
	}
	return out, nil
}

// GeomHash returns the hex of the first 16 bytes of the SHA-256 of the
// canonical geometry: mp written as little-endian WKB with every coordinate
// rounded to 7 decimals. Reformatting a GeoJSON file (whitespace, number
// spelling, digits beyond the 7th decimal) does not change it. mp is expected
// to be normalised (NormalizeGeometry).
func GeomHash(mp orb.MultiPolygon) string {
	h := sha256.New()
	var buf [8]byte
	scale := math.Pow10(geomHashDecimals)
	u32 := func(v uint32) {
		binary.LittleEndian.PutUint32(buf[:4], v)
		h.Write(buf[:4])
	}
	f64 := func(v float64) {
		r := math.Round(v*scale) / scale
		if r == 0 {
			r = 0 // no negative zero
		}
		binary.LittleEndian.PutUint64(buf[:8], math.Float64bits(r))
		h.Write(buf[:8])
	}
	h.Write([]byte{1}) // little endian
	u32(6)             // MultiPolygon
	u32(uint32(len(mp)))
	for _, poly := range mp {
		h.Write([]byte{1})
		u32(3) // Polygon
		u32(uint32(len(poly)))
		for _, ring := range poly {
			u32(uint32(len(ring)))
			for _, p := range ring {
				f64(p[0])
				f64(p[1])
			}
		}
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// Ref returns the area as a cell input.
func (a AreaSpec) Ref() InputRef {
	return InputRef{AreaID: a.ID, GeomHash: a.GeomHash, MaxZoom: a.MaxZoom}
}

// coverKey identifies a cached tile cover.
type coverKey struct {
	hash string
	zoom uint8
}

var (
	coverCache = newByteLRU[coverKey, *roaring64.Bitmap](defaultCoverCacheBytes, nil)
	cellsCache = newByteLRU[string, []CellID](defaultCellsCacheBytes, nil)
)

// AreaCover returns B_a for maxZoom: the tile cover of the area's geometry at
// maxZoom with every ancestor down to MinCellTileZoom, as tile ids of zoom
// MinCellTileZoom–maxZoom. The result is shared through a per-process cache
// keyed by (GeomHash, maxZoom) and must not be modified.
//
// The covers of the zooms are nested: B_a for zoom m holds exactly the tiles
// of B_a for zoom 15 whose zoom is at most m.
func AreaCover(a AreaSpec, maxZoom int) *roaring64.Bitmap {
	z := uint8(max(MinCellTileZoom, min(MaxTileZoom, maxZoom)))
	load := func(context.Context) (*roaring64.Bitmap, int64, error) {
		b := coverGeneralized(a.Geometry, z)
		return b, int64(b.GetSizeInBytes()) + 64, nil
	}
	if a.GeomHash == "" {
		b, _, _ := load(context.Background())
		return b
	}
	b, err := coverCache.getOrLoad(context.Background(), coverKey{a.GeomHash, z}, load)
	if err != nil { // the cache is never closed; compute without it
		b, _, _ = load(context.Background())
	}
	return b
}

// CellsOf returns the cells an area's tile set touches, in tile id (Hilbert)
// order: the z6 parents of the area's z7 cover. A z7 tile meets the polygon
// iff one of its descendants does, so this equals the cells B_a touches at
// every detail level. It is cached per process by GeomHash.
func CellsOf(a AreaSpec) []CellID {
	load := func(context.Context) ([]CellID, int64, error) {
		cells := cellsOfCover(coverAtZoom(a.Geometry, MinCellTileZoom))
		return cells, int64(len(cells))*8 + 64, nil
	}
	var cells []CellID
	if a.GeomHash == "" {
		cells, _, _ = load(context.Background())
	} else {
		var err error
		if cells, err = cellsCache.getOrLoad(context.Background(), a.GeomHash, load); err != nil {
			cells, _, _ = load(context.Background())
		}
	}
	return slices.Clone(cells)
}

func cellsOfCover(z7 *roaring64.Bitmap) []CellID {
	seen := make(map[uint64]bool)
	var ids []uint64
	it := z7.Iterator()
	for it.HasNext() {
		p := pmtiles.ParentID(it.Next())
		if !seen[p] {
			seen[p] = true
			ids = append(ids, p)
		}
	}
	slices.Sort(ids)
	cells := make([]CellID, len(ids))
	for i, id := range ids {
		_, x, y := pmtiles.IDToZxy(id)
		cells[i] = CellID{X: x, Y: y}
	}
	return cells
}

// SortCells sorts cells into tile id (Hilbert) order, the order of their
// data in an archive and the order the builder processes them in.
func SortCells(cells []CellID) {
	slices.SortFunc(cells, func(a, b CellID) int { return cmp.Compare(a.TileID(), b.TileID()) })
}

// TileID returns the z6 tile id of the cell.
func (c CellID) TileID() uint64 { return pmtiles.ZxyToID(CellZoom, c.X, c.Y) }

// zoomStart returns the first tile id of zoom z.
func zoomStart(z uint8) uint64 { return (uint64(1)<<(2*uint64(z)) - 1) / 3 }

// CellRange returns the tile ids [lo, hi) of the descendants of cell c at
// zoom z (z > CellZoom). The descendants of one z6 tile form one contiguous
// id range per zoom.
func CellRange(c CellID, z uint8) (lo, hi uint64) {
	shift := 2 * uint64(z-CellZoom)
	lo = zoomStart(z) + (c.TileID()-zoomStart(CellZoom))<<shift
	return lo, lo + uint64(1)<<shift
}

// CellBitmap returns every tile id of cell c at zoom MinCellTileZoom–maxZoom.
func CellBitmap(c CellID, maxZoom uint8) *roaring64.Bitmap {
	b := roaring64.New()
	for z := uint8(MinCellTileZoom); z <= maxZoom; z++ {
		lo, hi := CellRange(c, z)
		b.AddRange(lo, hi)
	}
	return b
}

// OverviewRelevance returns every tile id of zoom 0–6.
func OverviewRelevance() *roaring64.Bitmap {
	b := roaring64.New()
	b.AddRange(0, zoomStart(CellZoom+1))
	return b
}

// Relevance returns R_c: the union of B_a ∩ range(c) over the cell's inputs,
// each at its own detail level. A tile in several areas is in R_c once. An
// empty result means no input reaches into the cell's tiles; the cell is then
// removed rather than built.
func (s CellSpec) Relevance() *roaring64.Bitmap {
	maxZoom := uint8(MinCellTileZoom)
	for _, a := range s.Inputs {
		maxZoom = max(maxZoom, uint8(max(MinCellTileZoom, min(MaxTileZoom, a.MaxZoom))))
	}
	cell := CellBitmap(s.Cell, maxZoom)
	out := roaring64.New()
	for _, a := range s.Inputs {
		out.Or(roaring64.And(AreaCover(a, a.MaxZoom), cell))
	}
	return out
}

// InputRefs returns the cell's inputs in canonical order (area id, geometry
// hash, detail).
func (s CellSpec) InputRefs() []InputRef {
	refs := make([]InputRef, len(s.Inputs))
	for i, a := range s.Inputs {
		refs[i] = a.Ref()
	}
	SortInputRefs(refs)
	return refs
}

// SortInputRefs sorts refs into canonical order.
func SortInputRefs(refs []InputRef) {
	slices.SortFunc(refs, func(a, b InputRef) int {
		return cmp.Or(cmp.Compare(a.AreaID, b.AreaID), cmp.Compare(a.GeomHash, b.GeomHash), cmp.Compare(a.MaxZoom, b.MaxZoom))
	})
}

// Fingerprint returns the cell's fingerprint for schemaMajor (see
// FingerprintOf).
func (s CellSpec) Fingerprint(schemaMajor int) string {
	return FingerprintOf(s.InputRefs(), schemaMajor)
}

// FingerprintOf returns the hex SHA-256 of the canonical JSON of the sorted
// inputs, "|" and the schema major. Area names, routing or elevation
// toggles, auto-update and the maintenance window are not part of it; a
// changed geometry, detail level or schema major is.
func FingerprintOf(refs []InputRef, schemaMajor int) string {
	sorted := slices.Clone(refs)
	if sorted == nil {
		sorted = []InputRef{}
	}
	SortInputRefs(sorted)
	b, _ := json.Marshal(sorted) // a slice of plain structs always encodes
	h := sha256.New()
	h.Write(b)
	h.Write([]byte("|" + strconv.Itoa(schemaMajor)))
	return hex.EncodeToString(h.Sum(nil))
}

// ShrinkableFrom reports whether a cell built from oldInputs holds every tile
// a cell of newInputs needs: every new input (area id, geometry hash) is
// among the old ones with a detail level at least the new one. The new
// archive can then be cut from the old one without a download. An empty
// newInputs is vacuously shrinkable; the caller removes such a cell instead.
func ShrinkableFrom(newInputs, oldInputs []InputRef) bool {
	for _, n := range newInputs {
		ok := false
		for _, o := range oldInputs {
			if o.AreaID == n.AreaID && o.GeomHash == n.GeomHash && o.MaxZoom >= n.MaxZoom {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// coverGeneralized returns the cover of geometry at zoom maxZoom together
// with the covers of every zoom down to MinCellTileZoom.
//
// This equals generalising the maxZoom cover (adding every ancestor) but
// costs time in proportion to the polygon's perimeter, not its area: the
// interior of a polygon at zoom z is a set of id ranges, while generalising
// it walks every member (a billion ids for the world at zoom 15). Tiles that
// no ring crosses lie wholly inside or outside the polygon, so the parent of
// an interior tile is in the cover of the parent zoom; the ancestors of
// boundary tiles are added explicitly, which keeps the result a superset of
// the generalised cover under floating point ties.
func coverGeneralized(geometry orb.MultiPolygon, maxZoom uint8) *roaring64.Bitmap {
	mp := coverableGeometry(geometry)
	out := roaring64.New()
	for z := uint8(MinCellTileZoom); z <= maxZoom; z++ {
		boundary, interior := bitmapCover(mp, z)
		pmtiles.GeneralizeOr(boundary, MinCellTileZoom)
		out.Or(boundary)
		out.Or(interior)
	}
	return out
}

// coverAtZoom returns the cover of geometry at zoom z alone.
func coverAtZoom(geometry orb.MultiPolygon, z uint8) *roaring64.Bitmap {
	boundary, interior := bitmapCover(coverableGeometry(geometry), z)
	boundary.Or(interior)
	return boundary
}

func bitmapCover(mp orb.MultiPolygon, z uint8) (boundary, interior *roaring64.Bitmap) {
	if len(mp) == 0 {
		return roaring64.New(), roaring64.New()
	}
	b, i, err := pmtiles.BitmapMultiPolygon(z, mp)
	if err != nil { // only for a zoom above pmtiles.MaxSupportedZoom
		return roaring64.New(), roaring64.New()
	}
	return b, i
}

// coverableGeometry prepares a geometry for the tile cover so that every
// tile it yields lies on the grid: latitudes are clamped to ±MaxLatitude
// (the cover snaps the last fraction of a degree to the edge row), parts
// beyond the antimeridian are clipped and shifted back by 360°, and
// vertices on longitude 180 move just west of it (the cover would put them
// into a column past the last).
func coverableGeometry(geometry orb.MultiPolygon) orb.MultiPolygon {
	clamp := func(mp orb.MultiPolygon) orb.MultiPolygon {
		out := make(orb.MultiPolygon, 0, len(mp))
		for _, poly := range mp {
			var np orb.Polygon
			for i, ring := range poly {
				nr := make(orb.Ring, len(ring))
				for j, p := range ring {
					lon := p[0]
					if lon >= 180 {
						lon = 180 - antimeridianNudge
					}
					nr[j] = orb.Point{max(-180, lon), max(-MaxLatitude, min(MaxLatitude, p[1]))}
				}
				if len(nr) < 4 || planar.Area(nr) == 0 {
					if i == 0 {
						break
					}
					continue
				}
				np = append(np, nr)
			}
			if len(np) > 0 {
				out = append(out, np)
			}
		}
		return out
	}
	b := geometry.Bound()
	if b.Min[0] >= -180 && b.Max[0] <= 180 {
		return clamp(geometry)
	}
	var out orb.MultiPolygon
	for _, shift := range []float64{-360, 0, 360} {
		box := orb.Bound{Min: orb.Point{-180 + shift, -90}, Max: orb.Point{180 + shift, 90}}
		part := clip.MultiPolygon(box, geometry.Clone())
		for _, poly := range part {
			for _, ring := range poly {
				for j := range ring {
					ring[j][0] -= shift
				}
			}
		}
		out = append(out, clamp(part)...)
	}
	return out
}
