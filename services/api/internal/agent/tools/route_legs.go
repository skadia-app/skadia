package tools

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// routeCoordinate is the position of a point as the routing service gets it.
// A stop is on the line where the line has exactly this position.
func routeCoordinate(lng, lat float64) string {
	axis := func(v float64) string {
		if text := fmt.Sprintf("%.6f", v); text != "-0.000000" {
			return text
		}
		return "0.000000"
	}
	return axis(lng) + "," + axis(lat)
}

// stopVertices finds the vertices of the stops between start and end, in the
// order of the request. There must be exactly one way to place them: a route
// can pass the same position twice, and a stop beside the way has none.
func stopVertices(line routeLine, points []routeResolverRef) ([]int, routeObstacle) {
	stops := make([]string, 0, len(points))
	for _, p := range points[1 : len(points)-1] {
		stops = append(stops, routeCoordinate(p.Lng, p.Lat))
	}
	// ways[n] counts the ways to place the first n stops, up to two.
	ways := make([]int, len(stops)+1)
	ways[0] = 1
	vertices := make([]int, 0, len(stops))
	for v := 1; v < len(line)-1 && len(stops) > 0; v++ {
		here := routeCoordinate(line[v].lng, line[v].lat)
		if len(vertices) < len(stops) && stops[len(vertices)] == here {
			vertices = append(vertices, v)
		}
		for n := len(stops); n > 0; n-- {
			if stops[n-1] == here {
				ways[n] = min(2, ways[n]+ways[n-1])
			}
		}
	}
	switch ways[len(stops)] {
	case 0:
		return nil, obstacleViaMissing
	case 1:
		return vertices, ""
	default:
		return nil, obstacleViaUnclear
	}
}

// routeWaypoints are the requested points with new IDs. They keep the requested
// position, also where the way only begins beside it.
func routeWaypoints(points []routeResolverRef) []model.RouteWaypoint {
	out := make([]model.RouteWaypoint, len(points))
	for i, p := range points {
		out[i] = model.RouteWaypoint{ID: uuid.NewString(), LatLng: [2]float64{p.Lat, p.Lng}, Type: "via"}
	}
	out[0].Type, out[len(out)-1].Type = "start", "end"
	return out
}

// calculatedRoute is a single line with everything that is needed to save it.
type calculatedRoute struct {
	line    routeLine
	details routeDetails
	// networkM is the length along the ways, axisM the one the route planner
	// shows: the end of the elevation profile, if there is one.
	networkM, axisM float64
	ascentM         float64
	descentM        float64
}

// legs splits the route at its stops by the rule of the route planner
// (splitAtWaypoints): the length by the share of the line, climb and descent by
// the share of the leg, the profile and the parts of the way at the cuts.
func (r calculatedRoute) legs(waypoints []model.RouteWaypoint, stops []int) ([]model.RouteSegment, error) {
	bounds := slices.Concat([]int{0}, stops, []int{len(r.line) - 1})
	alongM := r.line.distancesM()
	lineM := alongM[len(alongM)-1]
	axisM, onAxis := make([]float64, len(bounds)), r.axisM/lineM
	shares := make([]float64, len(bounds)-1)
	for i, vertex := range bounds {
		axisM[i] = alongM[vertex] * onAxis
		if i > 0 {
			shares[i-1] = (alongM[vertex] - alongM[bounds[i-1]]) / lineM
		}
	}
	axisM[len(axisM)-1] = r.axisM

	profiles := cutProfile(r.details.profile, axisM)
	positions, elevations := r.line.positions(), r.line.elevations()
	climbs, descents := make([]float64, len(shares)), make([]float64, len(shares))
	for i := range shares {
		heights := elevations[bounds[i] : bounds[i+1]+1]
		if profiles != nil {
			heights = profileElevations(profiles[i])
		}
		climbs[i], descents[i], _ = climbAndDescent(heights)
	}
	gains, losses := apportion(r.ascentM, climbs, shares), apportion(r.descentM, descents, shares)

	legs := make([]model.RouteSegment, len(shares))
	for i := range legs {
		from, to := bounds[i], bounds[i+1]
		leg := model.RouteSegment{
			FromWaypoint: waypoints[i].ID, ToWaypoint: waypoints[i+1].ID, Mode: "routed", Smooth: true,
			DistanceM: r.networkM * shares[i], ElevationGain: gains[i], ElevationLoss: losses[i],
			Geometry: &model.GeoJSONLineString{Type: "LineString", Coordinates: positions[from : to+1]},
		}
		var err error
		if leg.SubSegments, err = json.Marshal(clipParts(r.details.parts, from, to, alongM[from]*r.networkM/lineM, alongM[to]*r.networkM/lineM)); err != nil {
			return nil, err
		}
		if profiles != nil {
			if leg.ElevationProfile, err = json.Marshal(profiles[i]); err != nil {
				return nil, err
			}
		}
		legs[i] = leg
	}
	return legs, nil
}

// apportion splits a total by weights, or by the shares of the length when the
// weights say nothing.
func apportion(total float64, weights, shares []float64) []float64 {
	var sum float64
	for _, w := range weights {
		sum += w
	}
	out := make([]float64, len(weights))
	for i := range out {
		if sum > 0 {
			out[i] = total * weights[i] / sum
		} else {
			out[i] = total * shares[i]
		}
	}
	return out
}

// clipParts limits the parts of the way to one leg. Their distances run along
// the ways, not along the profile.
func clipParts(parts []map[string]any, from, to int, fromM, toM float64) []map[string]any {
	out := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		start, end := int(part["from_idx"].(float64)), int(part["to_idx"].(float64))
		if start >= to || end <= from {
			continue
		}
		clipped := maps.Clone(part)
		clipped["from_idx"], clipped["to_idx"] = max(start, from)-from, min(end, to)-from
		if m, ok := part["from_dist_m"].(float64); ok {
			clipped["from_dist_m"] = max(m, fromM) - fromM
		}
		if m, ok := part["to_dist_m"].(float64); ok {
			clipped["to_dist_m"] = min(m, toM) - fromM
		}
		out = append(out, clipped)
	}
	return out
}

// profileCut is a place where a profile is cut: the sample there and the
// samples of the profile next to it.
type profileCut struct {
	sample        profileSample
	before, after int
}

// atSample cuts a profile at one of its samples.
func atSample(profile []profileSample, i int) profileCut {
	return profileCut{sample: profile[i], before: i - 1, after: i + 1}
}

// cutAt cuts a profile at a distance, at a sample of its own within a metre,
// else between two of them.
func cutAt(profile []profileSample, distM float64) profileCut {
	last := len(profile) - 1
	next, _ := slices.BinarySearchFunc(profile, distM, func(s profileSample, m float64) int {
		if s.DistM < m {
			return -1
		}
		return 1
	})
	switch {
	case next == 0:
		return atSample(profile, 0)
	case next > last || profile[next].DistM <= distM:
		return atSample(profile, min(next, last))
	}
	before, after := profile[next-1], profile[next]
	switch {
	case distM-before.DistM < 1:
		return atSample(profile, next-1)
	case after.DistM-distM < 1:
		return atSample(profile, next)
	}
	between := profileCut{sample: profileSample{DistM: distM}, before: next - 1, after: next}
	if before.EleM != nil && after.EleM != nil {
		ele := *before.EleM + (*after.EleM-*before.EleM)*(distM-before.DistM)/(after.DistM-before.DistM)
		between.sample.EleM = &ele
	}
	return between
}

// cutProfile splits a profile at distances. Every piece starts at zero. There
// is none without a profile.
func cutProfile(profile []profileSample, atM []float64) [][]profileSample {
	if len(profile) == 0 {
		return nil
	}
	last := len(profile) - 1
	cuts := make([]profileCut, len(atM))
	for i, m := range atM {
		cuts[i] = cutAt(profile, m)
	}
	// The profile can end with several samples at the same distance.
	if profile[last].DistM-atM[len(atM)-1] < 1 {
		cuts[len(cuts)-1] = atSample(profile, last)
	}
	out := make([][]profileSample, len(atM)-1)
	for i := range out {
		from, to := cuts[i], cuts[i+1]
		samples := []profileSample{from.sample}
		if from.before != to.before || from.after != to.after || from.sample.DistM != to.sample.DistM {
			if from.after <= to.before {
				samples = append(samples, profile[from.after:to.before+1]...)
			}
			samples = append(samples, to.sample)
		}
		for j := range samples {
			samples[j].DistM = math.Max(0, samples[j].DistM-from.sample.DistM)
		}
		out[i] = samples
	}
	return out
}
