package database

import (
	"errors"
	"math"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var ErrMapArea = errors.New("invalid search area")

const (
	mapSphereM     = 6_371_000.0
	mapWorldM      = 2 * math.Pi * orb.EarthRadius
	mapMaxLatitude = 85.0511287798066
)

// The index sees one or two ordinary geographic envelopes. The exact test
// uses either a spherical cap or the original projected, unwrapped polygon.
type searchArea struct {
	boxes  [2]*[4]float64
	shape  []byte
	radius *float64
	worlds int
}

func makeSearchArea(a model.MapArea) (searchArea, error) {
	if a.Center != nil {
		if a.Polygon != nil || a.RadiusM == nil || *a.RadiusM <= 0 || math.Abs(a.Center[1]) > 90 {
			return searchArea{}, ErrMapArea
		}
		return circleSearchArea(*a.Center, *a.RadiusM)
	}
	if a.RadiusM != nil || len(a.Polygon) < 3 || len(a.Polygon) > 8 {
		return searchArea{}, ErrMapArea
	}
	return polygonSearchArea(a.Polygon)
}

func (s *searchArea) bounds(west, south, east, north float64) {
	if east-west >= 360 {
		s.boxes[0] = &[4]float64{-180, south, 180, north}
		return
	}
	if west < -180 {
		west += 360
		east += 360
	}
	s.boxes[0] = &[4]float64{west, south, min(east, 180), north}
	if west == -180 {
		s.boxes[1] = &[4]float64{180, south, 180, north}
	} else if east >= 180 {
		s.boxes[1] = &[4]float64{-180, south, east - 360, north}
	}
}

func circleSearchArea(center model.MapPosition, radius float64) (searchArea, error) {
	var s searchArea
	center[0] = math.Remainder(center[0], 360)
	s.radius = &radius
	// Include both endpoints of any crossing edge. Even at high latitudes
	// the geodesic can leave the coordinate box of the stored straight line.
	s.circleBounds(center, (radius+2020)/mapSphereM)
	var err error
	s.shape, err = geo.MarshalEWKB(orb.Point(center), 4326)
	return s, err
}

func (s *searchArea) circleBounds(center model.MapPosition, radians float64) {
	angle := min(math.Pi, radians)
	dy := angle * 180 / math.Pi
	dx := 180.0
	if math.Abs(center[1])+dy < 90 {
		dx = math.Asin(math.Sin(angle)/math.Cos(center[1]*math.Pi/180)) * 180 / math.Pi
	}
	s.bounds(center[0]-dx, max(-90, center[1]-dy), center[0]+dx, min(90, center[1]+dy))
}

func polygonSearchArea(points []model.MapPosition) (searchArea, error) {
	var s searchArea
	west, east, south, north := points[0][0], points[0][0], 90.0, -90.0
	for _, p := range points {
		if math.Abs(p[1]) > mapMaxLatitude {
			return s, ErrMapArea
		}
		west, east = min(west, p[0]), max(east, p[0])
		south, north = min(south, p[1]), max(north, p[1])
	}
	// Bound work for malformed coordinates far beyond the map's zoom range.
	if east-west > 360*1024 {
		return s, ErrMapArea
	}
	shift := 360 * math.Floor((west+180)/360)
	west, east = west-shift, east-shift
	if west < -180 || west >= 180 {
		return s, ErrMapArea
	}
	ring := make(orb.Ring, len(points)+1)
	for i, p := range points {
		ring[i] = geo.PointToMercator(orb.Point{p[0] - shift, p[1]})
	}
	ring[len(points)] = ring[0]
	if !convexMapRing(ring) {
		return s, ErrMapArea
	}
	s.bounds(west, south, east, north)
	s.worlds = int(math.Floor((east + 180) / 360))
	var err error
	s.shape, err = geo.MarshalEWKB(orb.Polygon{ring}, 3857)
	return s, err
}

// Every other corner must be strictly on the same side of each directed
// edge. Testing only consecutive triples would also accept a star.
func convexMapRing(ring orb.Ring) bool {
	sign := 0
	for i, a := range ring[:len(ring)-1] {
		b := ring[i+1]
		for j, p := range ring[:len(ring)-1] {
			if j == i || j == (i+1)%(len(ring)-1) {
				continue
			}
			cross := (b[0]-a[0])*(p[1]-a[1]) - (b[1]-a[1])*(p[0]-a[0])
			if cross == 0 || (sign != 0 && (cross > 0) != (sign > 0)) {
				return false
			}
			if cross > 0 {
				sign = 1
			} else {
				sign = -1
			}
		}
	}
	return true
}
