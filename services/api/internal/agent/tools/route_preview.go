package tools

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// routePreview is what a calculated route leaves behind for later calls. It is
// written once and never changed, so a saved route is the one that was shown.
type routePreview struct {
	ProfileLabel   string            `json:"profile_label"`
	BaseProfile    string            `json:"base_profile"`
	ProfileVersion string            `json:"profile_version"`
	ProfileParams  map[string]string `json:"profile_params,omitempty"`
	// Points are the requested points, in the order of Route.Waypoints.
	Points []previewPoint `json:"points"`
	// Route is complete except for its name and sport.
	Route model.PlannedRoute `json:"route"`
}

// previewPoint is where a point came from. Its position is in the waypoint.
type previewPoint struct {
	Name   string `json:"name,omitempty"`
	Source string `json:"source"`
}

// routeAnswer is the short result of a calculation.
type routeAnswer struct {
	Status         string             `json:"status"`
	VersionCheck   string             `json:"segment_version_check"`
	ProfileKey     string             `json:"profile_key"`
	Profile        string             `json:"routing_profile"`
	Engine         string             `json:"routing_engine"`
	WaypointCount  int                `json:"waypoint_count"`
	LinePoints     int                `json:"line_point_count"`
	DistanceM      float64            `json:"distance_m"`
	AscentM        *float64           `json:"ascent_m,omitempty"`
	DescentM       *float64           `json:"descent_m,omitempty"`
	ComputedFrom   []string           `json:"computed_from_line,omitempty"`
	StartOffsetM   float64            `json:"start_offset_m,omitempty"`
	EndOffsetM     float64            `json:"end_offset_m,omitempty"`
	Saveable       bool               `json:"saveable"`
	SaveObstacle   routeObstacle      `json:"save_obstacle,omitempty"`
	SaveLimit      map[string]float64 `json:"save_limit,omitempty"`
	RouteLabel     string             `json:"route_label,omitempty"`
	PreviewToken   string             `json:"route_preview_token,omitempty"`
	PreviewExpires string             `json:"expires_at,omitempty"`
	ResolvedPoints []string           `json:"resolved_points,omitempty"`
	NameHint       string             `json:"name_hint,omitempty"`
	// Geometry and Note are only for an access that works without previews.
	Geometry map[string]any `json:"geometry,omitempty"`
	Note     string         `json:"note,omitempty"`
}

const (
	routeStatusCalculated = "calculated"
	// An offset below this is rounding of the routing service.
	minPointOffsetM = 1
)

// sameLength reports whether two lengths can belong to the same route. The
// service measures the ways with another formula than the route planner and in
// whole metres, which makes a difference of up to half a percent.
func sameLength(aM, bM float64) bool {
	return math.Abs(aM-bM) <= 5+max(aM, bM)/100
}

// answerRoute describes a calculated route and keeps it for later calls, if it
// can be saved as it is. Otherwise the answer says what stands in the way. An
// access without references gets the line itself, and nothing is kept.
func answerRoute(deps *Deps, request directRoute, points []routeResolverRef, route serviceRoute) (*routeAnswer, error) {
	answer, preview, err := describeRoute(request, points, route)
	if err != nil {
		return nil, err
	}
	if !deps.handsOutReferences() {
		answer.SaveObstacle, answer.SaveLimit = obstacleAccess, nil
		answer.Geometry, answer.Note = route.geometry(), routeNotSaved
		return answer, nil
	}
	if preview == nil {
		return answer, nil
	}
	refs, ok := issueReferences(deps, database.RouteReferencePreview, previewReferenceVersion, []routePreview{*preview})
	if !ok {
		answer.SaveObstacle = obstacleStore
		return answer, nil
	}
	answer.Saveable = true
	answer.RouteLabel, answer.PreviewToken = refs[0].Label, refs[0].ID
	answer.PreviewExpires = refs[0].ExpiresAt.UTC().Format(time.RFC3339)
	return answer, nil
}

// describeRoute returns the answer and the preview to keep, nil for a route
// that cannot be saved as it is.
func describeRoute(request directRoute, points []routeResolverRef, route serviceRoute) (*routeAnswer, *routePreview, error) {
	answer := &routeAnswer{
		Status: routeStatusCalculated, VersionCheck: request.versionCheck,
		ProfileKey: request.profile.key, Profile: request.profile.label, Engine: request.profile.engine(),
		WaypointCount: len(points),
	}
	var size routeLineSize
	for _, line := range route.lines {
		size.points += len(line)
		size.lengthM += line.lengthM()
	}
	answer.LinePoints = size.points

	details, fits := routeDetails{}, true
	if route.single {
		details, fits = route.details()
	}
	totals := route.totals(details.profile)
	axisM := totals.distanceM
	if n := len(details.profile); n > 0 {
		axisM = details.profile[n-1].DistM
	}
	answer.DistanceM = roundMetres(totals.distanceM)
	answer.AscentM, answer.DescentM = roundedMetres(totals.ascentM), roundedMetres(totals.descentM)
	answer.ComputedFrom = totals.computed

	refuse := func(reason routeObstacle) (*routeAnswer, *routePreview, error) {
		answer.SaveObstacle = reason
		return answer, nil, nil
	}
	if !route.single {
		return refuse(obstacleLines)
	}
	line := route.lines[0]
	answer.StartOffsetM, answer.EndOffsetM = pointOffsetM(points[0], line[0]), pointOffsetM(points[len(points)-1], line[len(line)-1])
	geometry, err := json.Marshal(model.GeoJSONLineString{Type: "LineString", Coordinates: line.positions()})
	if err != nil {
		return nil, nil, err
	}
	size.bytes = len(geometry)
	if reason := size.obstacle(); reason != "" {
		answer.SaveLimit = size.limit()
		return refuse(reason)
	}
	switch {
	case !fits:
		return refuse(obstacleDetails)
	case totals.brokenDistance || !sameLength(totals.distanceM, size.lengthM) || !sameLength(totals.distanceM, axisM) || route.hasOtherWays(axisM):
		return refuse(obstacleDistance)
	case totals.ascentM == nil || totals.descentM == nil:
		return refuse(obstacleElevation)
	}
	stops, reason := stopVertices(line, points)
	if reason != "" {
		return refuse(reason)
	}
	// From here on the length is the one the route planner shows.
	answer.DistanceM = roundMetres(axisM)

	calculated := calculatedRoute{line: line, details: details, networkM: totals.distanceM, axisM: axisM, ascentM: *totals.ascentM, descentM: *totals.descentM}
	preview := routePreview{
		ProfileLabel: request.profile.label, BaseProfile: request.profile.baseProfile, ProfileVersion: request.profile.version(),
		ProfileParams: request.params, Points: previewPoints(points),
		Route: model.PlannedRoute{
			Profile: request.profile.key, RoutingEngine: &answer.Engine, GeometryGeoJSON: string(geometry), Waypoints: routeWaypoints(points),
			TotalDistanceM: &axisM, TotalElevationGain: totals.ascentM, TotalElevationLoss: totals.descentM,
		},
	}
	if preview.Route.Segments, err = calculated.legs(preview.Route.Waypoints, stops); err != nil {
		return nil, nil, err
	}
	if len(details.profile) > 0 {
		if preview.Route.ElevationProfile, err = json.Marshal(details.profile); err != nil {
			return nil, nil, err
		}
	}
	if preview.Route.Enrichment, err = route.enrichment(); err != nil {
		return nil, nil, err
	}
	return answer, &preview, nil
}

// hasOtherWays reports ways to and from the line, or a length that includes
// them. The route planner would add them to the route.
func (r serviceRoute) hasOtherWays(axisM float64) bool {
	for _, name := range []string{"approach_from", "approach_to"} {
		if way, ok := r.properties[name]; ok && way != nil {
			if points, ok := way.([]any); !ok || len(points) > 0 {
				return true
			}
		}
	}
	if raw, ok := r.properties["total_distance_m"]; ok && raw != nil {
		m, _ := r.serviceNumber("total_distance_m")
		return !sameLength(m, axisM)
	}
	return false
}

// enrichment keeps what the service says about the ground, in the form the
// route planner saves it.
func (r serviceRoute) enrichment() (json.RawMessage, error) {
	out := map[string]any{}
	for _, key := range []string{
		"forest_pct", "protected_pct", "forest_ranges", "protected_ranges",
		"sac_ranges", "mtb_ranges", "vf_ranges", "vf_unknown_ranges", "summits_passed",
	} {
		if value, ok := r.properties[key]; ok {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	out["enrichment_version"] = 1
	return json.Marshal(out)
}

func previewPoints(points []routeResolverRef) []previewPoint {
	out := make([]previewPoint, len(points))
	for i, p := range points {
		out[i].Source = p.Source
		if p.Source != routeRefSourceUser {
			out[i].Name = p.Name
		}
	}
	return out
}

func pointOffsetM(p routeResolverRef, v routeVertex) float64 {
	if m := haversineMeters(p.Lat, p.Lng, v.lat, v.lng); m >= minPointOffsetM {
		return roundMetres(m)
	}
	return 0
}

// roundMetres drops digits nobody measured.
func roundMetres(m float64) float64 { return math.Round(m*10) / 10 }

func roundedMetres(m *float64) *float64 {
	if m == nil {
		return nil
	}
	rounded := roundMetres(*m)
	return &rounded
}

// readable reports whether the call may use every point of the preview now.
func (p routePreview) readable(rights agent.AccessRights) bool {
	return !slices.ContainsFunc(p.Points, func(point previewPoint) bool { return !placeReadable(rights, point.Source) })
}

// namesRoutePreview reports whether a call builds on an earlier preview.
func namesRoutePreview(args json.RawMessage) bool {
	var in struct {
		PreviewToken json.RawMessage `json:"preview_token"`
	}
	return json.Unmarshal(args, &in) == nil && len(in.PreviewToken) > 0
}

// loadRoutePreview returns a preview the call may use. A missing right looks
// like a preview that is gone.
func loadRoutePreview(deps *Deps, rights agent.AccessRights, token string) (routePreview, database.RouteReference, error) {
	preview, ref, err := loadReference[routePreview](deps, database.RouteReferencePreview, previewReferenceVersion, token)
	if errors.Is(err, errNoReference) || err == nil && (!preview.complete() || !preview.readable(rights)) {
		return routePreview{}, ref, agent.ErrRoutePreviewGone
	}
	return preview, ref, err
}

// complete protects against a payload that is no preview.
func (p routePreview) complete() bool {
	return len(p.Points) >= 2 && len(p.Points) == len(p.Route.Waypoints) && len(p.Route.Segments) == len(p.Points)-1 && p.Route.GeometryGeoJSON != "" && p.Route.TotalDistanceM != nil
}
