// Package pois defines SQL expressions for osm_pois rows aliased as p.
package pois

// PointSQL is the marker used by both search and map tiles. Keep distances
// and area measurements on p.geom so they include the whole outline.
const PointSQL = "ST_PointOnSurface(p.geom)"

// CoordinatesSQL returns the marker in latitude, longitude order.
const CoordinatesSQL = "ST_Y(" + PointSQL + ") AS lat, ST_X(" + PointSQL + ") AS lng"

// VisibleParkingSQL applies only to the map and reachable places. Parking
// with no access tag remains visible, including rows with no tags at all.
const VisibleParkingSQL = "(p.category <> 'parking' OR COALESCE(p.tags->>'access', '') NOT IN ('private', 'no'))"

// InAreaSQL narrows by the indexed geometry before testing the marker.
// area is a SQL expression with bound parameters.
func InAreaSQL(area string) string {
	return "p.geom && " + area + " AND ST_Intersects(" + PointSQL + ", " + area + ")"
}
