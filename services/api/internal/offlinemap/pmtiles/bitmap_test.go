package pmtiles

import (
	"testing"

	"github.com/RoaringBitmap/roaring/roaring64"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/maptile"
	"github.com/paulmach/orb/planar"
	"github.com/paulmach/orb/project"
)

func TestGeneralizeOr(t *testing.T) {
	b := roaring64.New()
	GeneralizeOr(b, 0)
	equal(t, uint64(0), b.GetCardinality())
	b = roaring64.New()
	b.Add(ZxyToID(3, 0, 0))
	GeneralizeOr(b, 0)
	equal(t, uint64(4), b.GetCardinality())
	equal(t, true, b.Contains(ZxyToID(2, 0, 0)))
	equal(t, true, b.Contains(ZxyToID(1, 0, 0)))
	equal(t, true, b.Contains(ZxyToID(0, 0, 0)))
}

func TestGeneralizeOrMinZoom(t *testing.T) {
	b := roaring64.New()
	b.Add(ZxyToID(3, 0, 0))
	GeneralizeOr(b, 2)
	equal(t, uint64(2), b.GetCardinality())
	equal(t, true, b.Contains(ZxyToID(2, 0, 0)))
	equal(t, false, b.Contains(ZxyToID(1, 0, 0)))
}

func TestBitmapMultiPolygon(t *testing.T) {
	// a box that spans many z7 tiles
	region, err := BboxRegion("5,45,25,55")
	noError(t, err)
	boundary, interior, err := BitmapMultiPolygon(7, region)
	noError(t, err)

	if boundary.GetCardinality() == 0 || interior.GetCardinality() == 0 {
		t.Fatalf("boundary %d, interior %d", boundary.GetCardinality(), interior.GetCardinality())
	}
	equal(t, false, boundary.Intersects(interior))

	projected := project.MultiPolygon(region.Clone(), project.WGS84.ToMercator)
	for it := interior.Iterator(); it.HasNext(); {
		z, x, y := IDToZxy(it.Next())
		equal(t, uint8(7), z)
		tile := maptile.New(x, y, maptile.Zoom(z))
		if !planar.MultiPolygonContains(projected, project.Point(tile.Center(), project.WGS84.ToMercator)) {
			t.Fatalf("interior tile %d/%d/%d lies outside the region", z, x, y)
		}
	}
	// the tile under a corner of the box is a boundary tile
	corner := maptile.At(orb.Point{5.0001, 45.0001}, 7)
	equal(t, true, boundary.Contains(ZxyToID(7, corner.X, corner.Y)))
}

func TestBitmapMultiPolygonZoomBound(t *testing.T) {
	region, err := BboxRegion("5,45,25,55")
	noError(t, err)
	_, _, err = BitmapMultiPolygon(MaxSupportedZoom+1, region)
	isError(t, err)
}
