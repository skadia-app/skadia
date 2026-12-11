package offlinemap

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/clip"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const (
	// DefaultAncestorCacheBytes bounds the cache of decoded ancestor tiles
	// of a process (estimated decoded size).
	DefaultAncestorCacheBytes = 64 << 20
	// DefaultOverzoomCacheBytes bounds the cache of finished overzoomed
	// tiles of a process.
	DefaultOverzoomCacheBytes = 64 << 20
	// OverzoomBuffer is the margin kept around an overzoomed tile, in units
	// of a 4096 extent (scaled to the layer's extent).
	OverzoomBuffer = 64

	// maxDecodedTileBytes bounds the decompressed size of an ancestor tile.
	maxDecodedTileBytes = 64 << 20
	// cachedTileOverhead is counted per cached finished tile on top of its
	// bytes.
	cachedTileOverhead = 64
)

// ErrOutOfRange is returned for a tile outside the served pyramid: zoom
// above MaxTileZoom, or x or y not below 2^z.
var ErrOutOfRange = errors.New("offlinemap: tile out of range")

// ErrUndecodableTile is returned when one stored tile cannot be
// decompressed, decoded, cut or encoded again. It concerns that tile only:
// the archive stays readable.
var ErrUndecodableTile = errors.New("offlinemap: undecodable tile")

// guardTile runs fn, turning a panic into ErrUndecodableTile: a defective
// tile can drive the decoder or the clipping into one.
func guardTile[T any](fn func() (T, error)) (v T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			v, err = zero, fmt.Errorf("%w: %v", ErrUndecodableTile, r)
		}
	}()
	return fn()
}

// CheckTile reports ErrOutOfRange unless z <= MaxTileZoom and x, y < 2^z.
func CheckTile(z, x, y uint32) error {
	_, err := tileAt(z, x, y)
	return err
}

// tileAt checks (z, x, y) like CheckTile and returns it as a tile address.
func tileAt(z, x, y uint32) (pmtiles.Zxy, error) {
	if z > MaxTileZoom {
		return pmtiles.Zxy{}, fmt.Errorf("%w: zoom %d above %d", ErrOutOfRange, z, MaxTileZoom)
	}
	if n := uint32(1) << z; x >= n || y >= n {
		return pmtiles.Zxy{}, fmt.Errorf("%w: %d/%d/%d", ErrOutOfRange, z, x, y)
	}
	return pmtiles.Zxy{Z: uint8(z), X: x, Y: y}, nil
}

// OverzoomOptions configures an Overzoomer. Zero values take the defaults.
type OverzoomOptions struct {
	AncestorCacheBytes int64 // decoded ancestors; default DefaultAncestorCacheBytes
	TileCacheBytes     int64 // finished tiles; default DefaultOverzoomCacheBytes
	Slots              int   // concurrent decodes and clips; default max(1, NumCPU/2)
}

// Overzoomer cuts tiles of a higher zoom out of a stored ancestor tile. It
// keeps decoded ancestors and finished tiles in byte-bounded LRUs and runs
// decoding and clipping under a semaphore, so concurrent requests cannot
// occupy every core. It is safe for concurrent use.
type Overzoomer struct {
	ancestors *byteLRU[ancestorKey, *decodedTile]
	tiles     *byteLRU[overzoomKey, OverzoomResult]
	sem       chan struct{}
}

type ancestorKey struct {
	archive  string
	ancestor uint64
}

type overzoomKey struct {
	archive  string
	ancestor uint64
	target   uint64
	gzip     bool
}

// OverzoomResult is one overzoomed tile. Empty means no feature is left in
// the target tile; Data is then nil.
type OverzoomResult struct {
	Data  []byte
	Gzip  bool // Data is gzip-compressed
	Empty bool
}

// NewOverzoomer returns an Overzoomer.
func NewOverzoomer(o OverzoomOptions) *Overzoomer {
	if o.AncestorCacheBytes <= 0 {
		o.AncestorCacheBytes = DefaultAncestorCacheBytes
	}
	if o.TileCacheBytes <= 0 {
		o.TileCacheBytes = DefaultOverzoomCacheBytes
	}
	if o.Slots <= 0 {
		o.Slots = max(1, runtime.NumCPU()/2)
	}
	return &Overzoomer{
		ancestors: newByteLRU[ancestorKey, *decodedTile](o.AncestorCacheBytes, nil),
		tiles:     newByteLRU[overzoomKey, OverzoomResult](o.TileCacheBytes, nil),
		sem:       make(chan struct{}, o.Slots),
	}
}

// Overzoom cuts target out of the stored tile ancestor of archive a. target
// must lie below (or be) the ancestor. The ancestor's bytes are read only
// when neither the finished tile nor the decoded ancestor is cached.
func (o *Overzoomer) Overzoom(ctx context.Context, a *Archive, ancestor TileRef, target pmtiles.Zxy, gzipOut bool) (OverzoomResult, error) {
	return o.OverzoomSource(ctx, OverzoomSource{
		ArchiveID:   a.ID(),
		Ancestor:    ancestor.Zxy(),
		Compression: a.Header().TileCompression,
		Load:        func(ctx context.Context) ([]byte, error) { return a.ReadTile(ctx, ancestor) },
	}, target, gzipOut)
}

// OverzoomSource names an ancestor tile for OverzoomSource.
type OverzoomSource struct {
	ArchiveID   string // immutable identity of the archive (its key)
	Ancestor    pmtiles.Zxy
	Compression pmtiles.Compression // of the stored bytes
	Load        func(context.Context) ([]byte, error)
}

// OverzoomSource is Overzoom for an ancestor given by its loader.
func (o *Overzoomer) OverzoomSource(ctx context.Context, src OverzoomSource, target pmtiles.Zxy, gzipOut bool) (OverzoomResult, error) {
	if err := checkDescendant(src.Ancestor, target); err != nil {
		return OverzoomResult{}, err
	}
	ancID := pmtiles.ZxyToID(src.Ancestor.Z, src.Ancestor.X, src.Ancestor.Y)
	key := overzoomKey{
		archive:  src.ArchiveID,
		ancestor: ancID,
		target:   pmtiles.ZxyToID(target.Z, target.X, target.Y),
		gzip:     gzipOut,
	}
	return o.tiles.getOrLoad(ctx, key, func(ctx context.Context) (OverzoomResult, int64, error) {
		dec, err := o.ancestors.getOrLoad(ctx, ancestorKey{archive: src.ArchiveID, ancestor: ancID}, func(ctx context.Context) (*decodedTile, int64, error) {
			raw, err := src.Load(ctx)
			if err != nil {
				return nil, 0, err
			}
			if err := o.acquire(ctx); err != nil {
				return nil, 0, err
			}
			defer o.release()
			dec, err := guardTile(func() (*decodedTile, error) { return decodeTile(raw, src.Compression) })
			if err != nil {
				return nil, 0, err
			}
			return dec, dec.size, nil
		})
		if err != nil {
			return OverzoomResult{}, 0, err
		}
		if err := o.acquire(ctx); err != nil {
			return OverzoomResult{}, 0, err
		}
		defer o.release()
		res, err := guardTile(func() (OverzoomResult, error) { return dec.cut(src.Ancestor, target, gzipOut) })
		if err != nil {
			return OverzoomResult{}, 0, err
		}
		return res, cachedTileOverhead + int64(len(res.Data)), nil
	})
}

func (o *Overzoomer) acquire(ctx context.Context) error {
	select {
	case o.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (o *Overzoomer) release() { <-o.sem }

// OverzoomBytes cuts target out of the stored ancestor tile data (compressed
// as compression says) without caches or the semaphore.
func OverzoomBytes(data []byte, compression pmtiles.Compression, ancestor, target pmtiles.Zxy, gzipOut bool) (res OverzoomResult, err error) {
	if err := checkDescendant(ancestor, target); err != nil {
		return OverzoomResult{}, err
	}
	return guardTile(func() (OverzoomResult, error) {
		dec, err := decodeTile(data, compression)
		if err != nil {
			return OverzoomResult{}, err
		}
		return dec.cut(ancestor, target, gzipOut)
	})
}

func checkDescendant(ancestor, target pmtiles.Zxy) error {
	if err := CheckTile(uint32(target.Z), target.X, target.Y); err != nil {
		return err
	}
	if err := CheckTile(uint32(ancestor.Z), ancestor.X, ancestor.Y); err != nil {
		return err
	}
	if ancestor.Z > target.Z {
		return fmt.Errorf("offlinemap: %d/%d/%d is not an ancestor of %d/%d/%d", ancestor.Z, ancestor.X, ancestor.Y, target.Z, target.X, target.Y)
	}
	d := target.Z - ancestor.Z
	if target.X>>d != ancestor.X || target.Y>>d != ancestor.Y {
		return fmt.Errorf("offlinemap: %d/%d/%d is not an ancestor of %d/%d/%d", ancestor.Z, ancestor.X, ancestor.Y, target.Z, target.X, target.Y)
	}
	return nil
}

// decodedTile is an ancestor tile decoded once and shared read-only by every
// cut from it.
type decodedTile struct {
	layers []decodedLayer
	size   int64 // estimated decoded size
}

type decodedLayer struct {
	name     string
	version  uint32
	extent   uint32
	features []decodedFeature
}

type decodedFeature struct {
	id    any
	props geojson.Properties
	geom  orb.Geometry
	bound orb.Bound
}

func decodeTile(data []byte, compression pmtiles.Compression) (*decodedTile, error) {
	switch compression {
	case pmtiles.Gzip:
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%w: ancestor tile: %w", ErrUndecodableTile, err)
		}
		raw, err := io.ReadAll(io.LimitReader(zr, maxDecodedTileBytes+1))
		_ = zr.Close()
		if err != nil {
			return nil, fmt.Errorf("%w: ancestor tile: %w", ErrUndecodableTile, err)
		}
		if len(raw) > maxDecodedTileBytes {
			return nil, fmt.Errorf("%w: ancestor tile decodes to more than %d bytes", ErrUndecodableTile, maxDecodedTileBytes)
		}
		data = raw
	case pmtiles.NoCompression, pmtiles.UnknownCompression:
	default:
		return nil, fmt.Errorf("offlinemap: ancestor tile: %w", pmtiles.ErrUnsupportedCompression)
	}
	layers, err := mvt.Unmarshal(data)
	if err != nil {
		return nil, fmt.Errorf("%w: decode ancestor tile: %w", ErrUndecodableTile, err)
	}
	t := &decodedTile{layers: make([]decodedLayer, 0, len(layers)), size: 256}
	for _, l := range layers {
		extent := l.Extent
		if extent == 0 {
			extent = mvt.DefaultExtent
		}
		dl := decodedLayer{name: l.Name, version: l.Version, extent: extent, features: make([]decodedFeature, 0, len(l.Features))}
		t.size += 128 + int64(len(l.Name))
		for _, f := range l.Features {
			if f == nil || f.Geometry == nil {
				continue
			}
			dl.features = append(dl.features, decodedFeature{id: f.ID, props: f.Properties, geom: f.Geometry, bound: f.Geometry.Bound()})
			t.size += 96 + 16*int64(countPoints(f.Geometry)) + propertyBytes(f.Properties)
		}
		t.layers = append(t.layers, dl)
	}
	return t, nil
}

// cut returns the target tile: every feature of the ancestor scaled to the
// target's grid, clipped to the target grown by the buffer, rounded to
// integer coordinates. Layers without features are dropped.
//
// The transform works on tile coordinates directly: a tile is a linear
// window of the web-mercator plane, so going from the ancestor's grid to the
// target's is a scale by 2^dz and a shift, exact for the integer
// coordinates of the stored tile. No latitude is involved, so nothing has to
// be clamped at the poles.
func (t *decodedTile) cut(ancestor, target pmtiles.Zxy, gzipOut bool) (OverzoomResult, error) {
	dz := target.Z - ancestor.Z
	scale := float64(uint64(1) << dz)
	dx := float64(target.X - ancestor.X<<dz) // target offset inside the ancestor, in target tiles
	dy := float64(target.Y - ancestor.Y<<dz)
	var out mvt.Layers
	for _, l := range t.layers {
		e := float64(l.extent)
		buf := e * OverzoomBuffer / mvt.DefaultExtent
		offX, offY := dx*e, dy*e
		box := orb.Bound{Min: orb.Point{-buf, -buf}, Max: orb.Point{e + buf, e + buf}}
		// The same window in the ancestor's coordinates, to skip features
		// that cannot reach the target.
		ancBox := orb.Bound{
			Min: orb.Point{(offX - buf) / scale, (offY - buf) / scale},
			Max: orb.Point{(offX + e + buf) / scale, (offY + e + buf) / scale},
		}
		tr := func(p orb.Point) orb.Point { return orb.Point{p[0]*scale - offX, p[1]*scale - offY} }
		var features []*geojson.Feature
		for _, f := range l.features {
			if !f.bound.Intersects(ancBox) {
				continue
			}
			g := clipGeometry(box, transform(f.geom, tr))
			if g == nil {
				continue
			}
			// Properties are passed on as decoded: the decoder yields every
			// integer value as a float64, so integers are written back as
			// doubles. Their values are unchanged.
			features = append(features, &geojson.Feature{Type: "Feature", ID: f.id, Geometry: g, Properties: f.props})
		}
		if len(features) == 0 {
			continue
		}
		out = append(out, &mvt.Layer{Name: l.name, Version: l.version, Extent: l.extent, Features: features})
	}
	if len(out) == 0 {
		return OverzoomResult{Empty: true}, nil
	}
	var (
		data []byte
		err  error
	)
	if gzipOut {
		data, err = mvt.MarshalGzipped(out)
	} else {
		data, err = mvt.Marshal(out)
	}
	if err != nil {
		return OverzoomResult{}, fmt.Errorf("%w: encode overzoomed tile: %w", ErrUndecodableTile, err)
	}
	return OverzoomResult{Data: data, Gzip: gzipOut}, nil
}

// transform returns a copy of g with every point mapped by tr.
func transform(g orb.Geometry, tr func(orb.Point) orb.Point) orb.Geometry {
	line := func(ls []orb.Point) []orb.Point {
		out := make([]orb.Point, len(ls))
		for i, p := range ls {
			out[i] = tr(p)
		}
		return out
	}
	switch g := g.(type) {
	case orb.Point:
		return tr(g)
	case orb.MultiPoint:
		return orb.MultiPoint(line(g))
	case orb.LineString:
		return orb.LineString(line(g))
	case orb.MultiLineString:
		out := make(orb.MultiLineString, len(g))
		for i, ls := range g {
			out[i] = line(ls)
		}
		return out
	case orb.Ring:
		return orb.Ring(line(g))
	case orb.Polygon:
		out := make(orb.Polygon, len(g))
		for i, r := range g {
			out[i] = line(r)
		}
		return out
	case orb.MultiPolygon:
		out := make(orb.MultiPolygon, len(g))
		for i, p := range g {
			out[i] = make(orb.Polygon, len(p))
			for j, r := range p {
				out[i][j] = line(r)
			}
		}
		return out
	default:
		return nil // the vector tile format has no other geometry types
	}
}

// clipGeometry clips g (which it may modify) to box, rounds the result to
// integer coordinates and drops parts that became degenerate. It returns
// nil when nothing is left.
func clipGeometry(box orb.Bound, g orb.Geometry) orb.Geometry {
	switch g := g.(type) {
	case orb.Point:
		if !box.Contains(g) {
			return nil
		}
		return roundPoint(g)
	case orb.MultiPoint:
		var out orb.MultiPoint
		for _, p := range g {
			if box.Contains(p) {
				out = append(out, roundPoint(p))
			}
		}
		switch len(out) {
		case 0:
			return nil
		case 1:
			return out[0]
		}
		return out
	case orb.LineString:
		return cleanLines(clip.LineString(box, g))
	case orb.MultiLineString:
		return cleanLines(clip.MultiLineString(box, g))
	case orb.Ring:
		return cleanPolygons(orb.MultiPolygon{{g}}, box)
	case orb.Polygon:
		return cleanPolygons(orb.MultiPolygon{g}, box)
	case orb.MultiPolygon:
		return cleanPolygons(g, box)
	default:
		return nil
	}
}

func roundPoint(p orb.Point) orb.Point { return orb.Point{math.Round(p[0]), math.Round(p[1])} }

// roundLine rounds the points and drops consecutive duplicates.
func roundLine(ls []orb.Point) []orb.Point {
	out := ls[:0]
	for _, p := range ls {
		p = roundPoint(p)
		if len(out) > 0 && out[len(out)-1] == p {
			continue
		}
		out = append(out, p)
	}
	return out
}

func cleanLines(mls orb.MultiLineString) orb.Geometry {
	var out orb.MultiLineString
	for _, ls := range mls {
		ls = roundLine(ls)
		if len(ls) >= 2 {
			out = append(out, ls)
		}
	}
	switch len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	}
	return out
}

func cleanPolygons(mp orb.MultiPolygon, box orb.Bound) orb.Geometry {
	var out orb.MultiPolygon
	for _, p := range mp {
		if len(p) == 0 || len(p[0]) == 0 {
			continue
		}
		outer := cleanRing(clip.Ring(box, p[0]))
		if outer == nil {
			continue
		}
		poly := orb.Polygon{outer}
		for _, hole := range p[1:] {
			if len(hole) == 0 {
				continue
			}
			if r := cleanRing(clip.Ring(box, hole)); r != nil {
				poly = append(poly, r)
			}
		}
		out = append(out, poly)
	}
	switch len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	}
	return out
}

// cleanRing rounds a clipped ring, keeps it closed and drops it when it has
// no area left or rounding flipped its orientation (which would turn an
// outer ring into a hole or the reverse).
func cleanRing(r orb.Ring) orb.Ring {
	if len(r) == 0 {
		return nil
	}
	before := ringArea2(closeRing(r))
	pts := roundLine(r)
	if len(pts) > 1 && pts[0] == pts[len(pts)-1] {
		pts = pts[:len(pts)-1]
	}
	if len(pts) < 3 {
		return nil
	}
	ring := orb.Ring(append(pts, pts[0]))
	after := ringArea2(ring)
	if after == 0 || (after > 0) != (before > 0) {
		return nil
	}
	return ring
}

// closeRing returns r closed (a copy only when it was open).
func closeRing(r orb.Ring) orb.Ring {
	if len(r) > 0 && r[0] != r[len(r)-1] {
		return append(append(orb.Ring(nil), r...), r[0])
	}
	return r
}

// ringArea2 returns twice the signed area of a closed ring.
func ringArea2(r orb.Ring) float64 {
	var a float64
	for i := 0; i+1 < len(r); i++ {
		a += r[i][0]*r[i+1][1] - r[i+1][0]*r[i][1]
	}
	return a
}

func countPoints(g orb.Geometry) int {
	switch g := g.(type) {
	case orb.Point:
		return 1
	case orb.MultiPoint:
		return len(g)
	case orb.LineString:
		return len(g)
	case orb.MultiLineString:
		n := 0
		for _, ls := range g {
			n += len(ls)
		}
		return n
	case orb.Ring:
		return len(g)
	case orb.Polygon:
		n := 0
		for _, r := range g {
			n += len(r)
		}
		return n
	case orb.MultiPolygon:
		n := 0
		for _, p := range g {
			for _, r := range p {
				n += len(r)
			}
		}
		return n
	default:
		return 0
	}
}

func propertyBytes(p geojson.Properties) int64 {
	var n int64
	for k, v := range p {
		n += 32 + int64(len(k))
		if s, ok := v.(string); ok {
			n += int64(len(s))
		} else {
			n += 8
		}
	}
	return n
}

// Stats reports the entries and counted bytes of the two caches.
func (o *Overzoomer) Stats() (ancestors int, ancestorBytes int64, tiles int, tileBytes int64) {
	ancestors, ancestorBytes = o.ancestors.stats()
	tiles, tileBytes = o.tiles.stats()
	return
}
