// Copied from github.com/protomaps/go-pmtiles v1.31.2 (pmtiles/region.go),
// trimmed. Copyright 2021 Protomaps LLC; BSD-3-Clause, see LICENSE.

package pmtiles

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"
)

func bboxToMultiPolygon(minLon, minLat, maxLon, maxLat float64) orb.MultiPolygon {
	if minLon > maxLon {
		return orb.MultiPolygon{
			{{{minLon, maxLat}, {180, maxLat}, {180, minLat}, {minLon, minLat}, {minLon, maxLat}}},
			{{{-180, maxLat}, {maxLon, maxLat}, {maxLon, minLat}, {-180, minLat}, {-180, maxLat}}},
		}
	}
	return orb.MultiPolygon{{{{minLon, maxLat}, {maxLon, maxLat}, {maxLon, minLat}, {minLon, minLat}, {minLon, maxLat}}}}
}

// BboxRegion parses a "minLon,minLat,maxLon,maxLat" string into an
// orb.MultiPolygon region. A box with minLon > maxLon crosses the
// antimeridian and becomes two polygons.
func BboxRegion(bbox string) (orb.MultiPolygon, error) {
	parts := strings.Split(bbox, ",")
	if len(parts) != 4 {
		return nil, fmt.Errorf("pmtiles: bbox needs 4 comma separated numbers, got %d", len(parts))
	}
	var v [4]float64
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return nil, err
		}
		v[i] = f
	}
	return bboxToMultiPolygon(v[0], v[1], v[2], v[3]), nil
}

// ErrNoGeometry is returned by UnmarshalRegion when the input holds no polygon.
var ErrNoGeometry = errors.New("pmtiles: no polygon geometry")

// UnmarshalRegion parses JSON bytes into an orb.MultiPolygon region. It
// accepts a feature collection, a feature or a bare geometry; only polygons
// and multipolygons count.
func UnmarshalRegion(data []byte) (orb.MultiPolygon, error) {
	fc, err := geojson.UnmarshalFeatureCollection(data)

	if err == nil {
		retval := make([]orb.Polygon, 0)
		for _, f := range fc.Features {
			switch v := f.Geometry.(type) {
			case orb.Polygon:
				retval = append(retval, v)
			case orb.MultiPolygon:
				retval = append(retval, v...)
			}
		}
		if len(retval) > 0 {
			return retval, nil
		}
	}

	f, err := geojson.UnmarshalFeature(data)

	if err == nil {
		switch v := f.Geometry.(type) {
		case orb.Polygon:
			return []orb.Polygon{v}, nil
		case orb.MultiPolygon:
			return v, nil
		}
	}

	g, err := geojson.UnmarshalGeometry(data)

	if err != nil {
		return nil, err
	}

	switch v := g.Geometry().(type) {
	case orb.Polygon:
		return []orb.Polygon{v}, nil
	case orb.MultiPolygon:
		return v, nil
	}

	return nil, ErrNoGeometry
}
