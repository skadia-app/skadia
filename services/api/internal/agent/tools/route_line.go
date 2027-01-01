package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/routing/brouterenrich"
)

// routeObstacle says why a calculated route can only be shown. It is also the
// reason code of the result, so it stays when the result is shortened.
type routeObstacle string

const (
	obstaclePoints     routeObstacle = "route_too_many_points"
	obstacleLength     routeObstacle = "route_too_long"
	obstacleBytes      routeObstacle = "route_too_large"
	obstacleLines      routeObstacle = "route_several_lines"
	obstacleViaMissing routeObstacle = "route_via_unmatched"
	obstacleViaUnclear routeObstacle = "route_via_ambiguous"
	obstacleElevation  routeObstacle = "route_unknown_elevation"
	obstacleDistance   routeObstacle = "route_unclear_distance"
	obstacleDetails    routeObstacle = "route_incomplete_details"
	obstacleStore      routeObstacle = "route_preview_unavailable"
)

// routeLineSize is what the limits of a route line apply to. Reaching a limit
// is allowed.
type routeLineSize struct {
	points  int
	lengthM float64
	bytes   int
}

func (s routeLineSize) obstacle() routeObstacle {
	switch {
	case s.points > maxRouteGeometryVertices:
		return obstaclePoints
	case s.lengthM > maxRouteGeometryLengthM:
		return obstacleLength
	case s.bytes > maxRouteGeometryBytes:
		return obstacleBytes
	}
	return ""
}

// limit tells the size and the limit it exceeds.
func (s routeLineSize) limit() map[string]float64 {
	switch s.obstacle() {
	case obstaclePoints:
		return map[string]float64{"points": float64(s.points), "max_points": maxRouteGeometryVertices}
	case obstacleLength:
		return map[string]float64{"length_m": math.Round(s.lengthM), "max_length_m": maxRouteGeometryLengthM}
	case obstacleBytes:
		return map[string]float64{"bytes": float64(s.bytes), "max_bytes": maxRouteGeometryBytes}
	}
	return nil
}

// routeVertex is a point of a calculated line. ele is NaN if it is unknown.
type routeVertex struct{ lng, lat, ele float64 }

func (v routeVertex) samePlace(o routeVertex) bool { return v.lng == o.lng && v.lat == o.lat }

type routeLine []routeVertex

// distancesM are the distances of the points from the start, by the same
// formula as in the route planner.
func (l routeLine) distancesM() []float64 {
	out := make([]float64, len(l))
	for i := 1; i < len(l); i++ {
		out[i] = out[i-1] + haversineMeters(l[i-1].lat, l[i-1].lng, l[i].lat, l[i].lng)
	}
	return out
}

func (l routeLine) lengthM() float64 { return l.distancesM()[len(l)-1] }

func (l routeLine) elevations() []float64 {
	out := make([]float64, len(l))
	for i, v := range l {
		out[i] = v.ele
	}
	return out
}

// profile is the elevation profile along the line, over the same distances as in
// the route planner. There is none if a height is unknown.
func (l routeLine) profile() []profileSample {
	out := make([]profileSample, 0, len(l))
	for i, distM := range l.distancesM() {
		ele := l[i].ele
		if math.IsNaN(ele) {
			return nil
		}
		// A saved profile has one sample for each distance.
		if i == 0 || distM > out[len(out)-1].DistM {
			out = append(out, profileSample{DistM: distM, EleM: &ele})
		}
	}
	return out
}

func (l routeLine) positions() [][]float64 {
	out := make([][]float64, len(l))
	for i, v := range l {
		out[i] = []float64{v.lng, v.lat}
	}
	return out
}

// geometry is the whole line of the route, in the form search_pois_on_route
// takes.
func (r serviceRoute) geometry() map[string]any {
	if len(r.lines) == 1 {
		return map[string]any{"type": "LineString", "coordinates": r.lines[0].positions()}
	}
	lines := make([][][]float64, len(r.lines))
	for i, line := range r.lines {
		lines[i] = line.positions()
	}
	return map[string]any{"type": "MultiLineString", "coordinates": lines}
}

// serviceRoute is a route as the routing service sent it.
type serviceRoute struct {
	lines []routeLine
	// single says that the answer holds one line, so nothing has to be joined
	// or left out.
	single     bool
	properties map[string]any
}

var errNoServiceRoute = errors.New("routing service sent no usable route")

// readServiceRoute reads the lines of an answer. One without a valid line, and
// a straight line in place of a route, are no calculated route.
func readServiceRoute(result map[string]any) (serviceRoute, error) {
	route := serviceRoute{single: result["geometry"] == nil && result["geometry_geojson"] == nil}
	features, _ := result["features"].([]any)
	withLine := 0
	for _, item := range features {
		feature, _ := item.(map[string]any)
		geometry, _ := feature["geometry"].(map[string]any)
		parts := []any{geometry["coordinates"]}
		switch geometry["type"] {
		case "LineString":
		case "MultiLineString":
			parts, _ = geometry["coordinates"].([]any)
			route.single = false
		default:
			continue
		}
		properties, _ := feature["properties"].(map[string]any)
		if properties["fallback"] == true || len(parts) == 0 {
			return route, errNoServiceRoute
		}
		for _, part := range parts {
			line, err := readRouteLine(part)
			if err != nil {
				return route, err
			}
			route.lines = append(route.lines, line)
		}
		withLine++
		route.properties = properties
	}
	switch withLine {
	case 0:
		return route, errNoServiceRoute
	case 1:
	default:
		// The totals belong to one of them only.
		route.single, route.properties = false, nil
	}
	return route, nil
}

func readRouteLine(raw any) (routeLine, error) {
	points, _ := raw.([]any)
	line := make(routeLine, 0, len(points))
	distinct, hasHeights := false, false
	for _, item := range points {
		values, _ := item.([]any)
		if len(values) < 2 {
			return nil, errNoServiceRoute
		}
		lng, lngOK := values[0].(float64)
		lat, latOK := values[1].(float64)
		if !lngOK || !latOK || !validLatLng(lat, lng) {
			return nil, errNoServiceRoute
		}
		vertex := routeVertex{lng: lng, lat: lat, ele: math.NaN()}
		if len(values) > 2 {
			if ele, ok := values[2].(float64); ok && brouterenrich.PlausibleElevation(ele) {
				vertex.ele = ele
				hasHeights = hasHeights || ele != 0
			}
		}
		distinct = distinct || len(line) > 0 && !vertex.samePlace(line[0])
		line = append(line, vertex)
	}
	if !distinct {
		return nil, errNoServiceRoute
	}
	// Zero everywhere stands for no heights at all.
	if !hasHeights {
		for i := range line {
			line[i].ele = math.NaN()
		}
	}
	return line, nil
}

func (r serviceRoute) lengthM() (sum float64) {
	for _, line := range r.lines {
		sum += line.lengthM()
	}
	return sum
}

// serviceNumber returns the first value the service sent under one of the
// names. It is NaN if that is no finite number of at least zero.
func (r serviceRoute) serviceNumber(names ...string) (value float64, sent bool) {
	for _, name := range names {
		if raw, ok := r.properties[name]; ok && raw != nil {
			v, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(raw)), 64)
			if err != nil || math.IsInf(v, 0) || v < 0 {
				v = math.NaN()
			}
			return v, true
		}
	}
	return math.NaN(), false
}

// profileSample is a point of an elevation profile, null where the elevation
// is unknown.
type profileSample struct {
	DistM float64  `json:"dist_m"`
	EleM  *float64 `json:"ele_m"`
}

func (p profileSample) elevation() float64 {
	if p.EleM == nil {
		return math.NaN()
	}
	return *p.EleM
}

// routeDetails is what the service says about parts of the line.
type routeDetails struct {
	profile []profileSample
	parts   []map[string]any
}

// details reads the elevation profile and the parts of a single line. Without a
// profile the heights of the line make one. ok is false when they do not fit it.
func (r serviceRoute) details() (out routeDetails, ok bool) {
	read := func(name string, into any) bool {
		value, sent := r.properties[name]
		if !sent || value == nil {
			return true
		}
		raw, err := json.Marshal(value)
		return err == nil && json.Unmarshal(raw, into) == nil
	}
	var samples []struct {
		DistM *float64 `json:"dist_m"`
		EleM  *float64 `json:"ele_m"`
	}
	if !read("elevation_profile", &samples) || !read("segments", &out.parts) || len(samples) == 1 {
		return out, false
	}
	previous := 0.0
	for i, sample := range samples {
		if sample.DistM == nil || *sample.DistM < previous || i == 0 && *sample.DistM != 0 {
			return out, false
		}
		previous = *sample.DistM
		out.profile = append(out.profile, profileSample{DistM: previous, EleM: sample.EleM})
	}
	if len(samples) == 0 {
		out.profile = r.lines[0].profile()
	}
	return out, partsFit(out.parts, len(r.lines[0])-1)
}

// partsFit reports whether the parts follow each other on the points of a line
// and name both of their distances or none.
func partsFit(parts []map[string]any, lastPoint int) bool {
	last := 0.0
	for _, part := range parts {
		from, fromOK := part["from_idx"].(float64)
		to, toOK := part["to_idx"].(float64)
		if !fromOK || !toOK || from != math.Trunc(from) || to != math.Trunc(to) || from < last || to <= from || to > float64(lastPoint) {
			return false
		}
		last = to
		fromM, hasFrom := part["from_dist_m"]
		toM, hasTo := part["to_dist_m"]
		if !hasFrom && !hasTo {
			continue
		}
		start, startOK := fromM.(float64)
		end, endOK := toM.(float64)
		if !startOK || !endOK || start < 0 || end < start {
			return false
		}
	}
	return true
}

// climbAndDescent adds up the differences between known neighbours, as the
// route planner does. complete says that there was no gap.
func climbAndDescent(elevations []float64) (climb, descent float64, complete bool) {
	complete = len(elevations) > 1
	for i, ele := range elevations {
		if math.IsNaN(ele) {
			complete = false
		}
		if i == 0 || math.IsNaN(ele) || math.IsNaN(elevations[i-1]) {
			continue
		}
		if diff := ele - elevations[i-1]; diff > 0 {
			climb += diff
		} else {
			descent -= diff
		}
	}
	return climb, descent, complete
}

// routeTotals are the totals of a route. The climb or the descent is nil when
// nobody knows it, never zero instead.
type routeTotals struct {
	distanceM         float64
	ascentM, descentM *float64
	// computed names the totals that come from the line, not from the service.
	computed []string
	// brokenDistance says that the service sent a length that is none.
	brokenDistance bool
}

func (r serviceRoute) totals(profile []profileSample) routeTotals {
	var out routeTotals
	distanceM, sent := r.serviceNumber("distance_m", "track-length")
	out.brokenDistance = sent && !(distanceM > 0)
	if !sent || out.brokenDistance {
		distanceM = r.lengthM()
		out.computed = append(out.computed, "distance_m")
	}
	out.distanceM = distanceM

	climb, drop := math.NaN(), math.NaN()
	if r.single {
		elevations := r.lines[0].elevations()
		if len(profile) > 0 {
			elevations = profileElevations(profile)
		}
		if up, down, complete := climbAndDescent(elevations); complete {
			climb, drop = up, down
		}
	}
	ascentM, ascentSent := r.serviceNumber("ascent_m", "filtered ascend")
	descentM, descentSent := r.serviceNumber("descent_m", "filtered descend")
	// The service leaves out small ups and downs. The other sum has to do the
	// same, so it follows from the heights of both ends.
	switch {
	case !ascentSent && !descentSent:
		ascentM, descentM = climb, drop
	case !descentSent:
		descentM = max(0, ascentM-(climb-drop))
	case !ascentSent:
		ascentM = max(0, descentM+(climb-drop))
	}
	known := func(name string, m float64, sent bool) *float64 {
		if math.IsNaN(m) {
			return nil
		}
		if !sent {
			out.computed = append(out.computed, name)
		}
		return &m
	}
	out.ascentM = known("ascent_m", ascentM, ascentSent)
	out.descentM = known("descent_m", descentM, descentSent)
	return out
}

func profileElevations(profile []profileSample) []float64 {
	out := make([]float64, len(profile))
	for i, sample := range profile {
		out[i] = sample.elevation()
	}
	return out
}
