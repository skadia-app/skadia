// Copied from github.com/protomaps/go-pmtiles v1.31.2 (pmtiles/bitmap.go),
// trimmed. Copyright 2021 Protomaps LLC; BSD-3-Clause, see LICENSE.

package pmtiles

import (
	"fmt"

	"github.com/RoaringBitmap/roaring/roaring64"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/maptile"
	"github.com/paulmach/orb/maptile/tilecover"
	"github.com/paulmach/orb/planar"
	"github.com/paulmach/orb/project"
)

// BitmapMultiPolygon covers a multipolygon with tiles of one zoom. It returns
// the tile ids that the polygon boundaries cross and the ids of tiles that
// lie wholly inside the polygon (as the runs between boundary tiles of the
// Hilbert order). zoom must not exceed MaxSupportedZoom.
func BitmapMultiPolygon(zoom uint8, multipolygon orb.MultiPolygon) (*roaring64.Bitmap, *roaring64.Bitmap, error) {
	if zoom > MaxSupportedZoom {
		return nil, nil, fmt.Errorf("pmtiles: zoom %d exceeds %d", zoom, MaxSupportedZoom)
	}
	boundarySet := roaring64.New()

	for _, polygon := range multipolygon {
		for _, ring := range polygon {
			boundaryTiles, err := tilecover.Geometry(orb.LineString(ring), maptile.Zoom(zoom)) // TODO is this buffer-aware?
			if err != nil {
				return nil, nil, fmt.Errorf("pmtiles: tile cover of a ring: %w", err)
			}
			for tile := range boundaryTiles {
				boundarySet.Add(ZxyToID(uint8(tile.Z), tile.X, tile.Y))
			}
		}
	}

	multipolygonProjected := project.MultiPolygon(multipolygon.Clone(), project.WGS84.ToMercator)

	interiorSet := roaring64.New()
	i := boundarySet.Iterator()
	for i.HasNext() {
		id := i.Next()
		if !boundarySet.Contains(id+1) && i.HasNext() {
			z, x, y := IDToZxy(id + 1)
			tile := maptile.New(x, y, maptile.Zoom(z))
			if planar.MultiPolygonContains(multipolygonProjected, project.Point(tile.Center(), project.WGS84.ToMercator)) {
				interiorSet.AddRange(id+1, i.PeekNext())
			}
		}
	}

	return boundarySet, interiorSet, nil
}

// GeneralizeOr adds every ancestor of the ids in r down to minzoom, in place.
func GeneralizeOr(r *roaring64.Bitmap, minzoom uint8) {
	if r.GetCardinality() == 0 {
		return
	}
	maxZ, _, _ := IDToZxy(r.ReverseIterator().Next())

	var temp *roaring64.Bitmap
	var toIterate *roaring64.Bitmap

	temp = roaring64.New()
	toIterate = r

	for currentZ := int(maxZ); currentZ > int(minzoom); currentZ-- {
		iter := toIterate.Iterator()
		for iter.HasNext() {
			parentID := ParentID(iter.Next())
			temp.Add(parentID)
		}
		toIterate = temp
		r.Or(temp)
		temp = roaring64.New()
	}
}
