package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// routePoint is a point the model names: a reference from a place search or
// coordinates.
type routePoint struct {
	Ref string   `json:"ref,omitempty"`
	Lat *float64 `json:"lat,omitempty"`
	Lng *float64 `json:"lng,omitempty"`
}

type routeResolverRef struct {
	Kind        string `json:"kind"`
	Source      string `json:"source"`
	SourceID    string `json:"source_id,omitempty"`
	SourceOSMID string `json:"source_osm_id,omitempty"`
	// ObjectKind says whether SourceOSMID numbers a node, a way or a
	// relation; "" when unknown.
	ObjectKind string `json:"object_kind,omitempty"`
	// GeometryKind is the geometry of the map object (geosearch.Geometry*).
	// The coordinates of a line or an area are one point on it, not a way in.
	GeometryKind string  `json:"geometry_kind,omitempty"`
	Name         string  `json:"name"`
	Lat          float64 `json:"lat"`
	Lng          float64 `json:"lng"`
}

// isOrientation reports whether the coordinates only show where a line or an
// area lies.
func (r routeResolverRef) isOrientation() bool {
	return r.GeometryKind == geosearch.GeometryLine || r.GeometryKind == geosearch.GeometryPolygon
}

// isPrecise reports whether the coordinates are the place itself.
func (r routeResolverRef) isPrecise() bool { return r.GeometryKind == geosearch.GeometryPoint }

const (
	// routeRefPrefix starts every reference a tool hands out for a place.
	routeRefPrefix = model.RouteRefPrefix
	// routeRefSourceUserLocation marks a reference to a saved place.
	routeRefSourceUserLocation = "user_location"
	// routeRefSourceUser marks coordinates given in the call.
	routeRefSourceUser = "user"
)

// Why a named point cannot be used. The texts reach the model, so they hold
// no value of the call.
type routePointError string

func (e routePointError) Error() string { return string(e) }

const (
	errRoutePointForm  = routePointError("needs either one ref or both lat and lng")
	errRoutePointRange = routePointError("has coordinates out of range")
	// errRoutePointRef covers unknown, expired and foreign references and
	// ones without the right to read them alike.
	errRoutePointRef = routePointError("has a reference that is unknown or expired; resolve the place again")
)

// inField names the argument of a point that cannot be used. Everything else
// is a failed call and tells the model nothing.
func inField(field string, err error) error {
	if refused, ok := errors.AsType[routePointError](err); ok {
		return agent.ToolInputError(field + " " + refused.Error())
	}
	return err
}

// loadPlace returns the place of a reference of the account.
func loadPlace(deps *Deps, raw string) (routeResolverRef, error) {
	if !deps.handsOutReferences() {
		return routeResolverRef{}, errRoutePointNoRefs
	}
	id, ok := strings.CutPrefix(raw, routeRefPrefix)
	if !ok {
		return routeResolverRef{}, errRoutePointRef
	}
	place, _, err := loadReference[routeResolverRef](deps, database.RouteReferencePlace, placeReferenceVersion, id)
	switch {
	case errors.Is(err, errNoReference), err == nil && !validLatLng(place.Lat, place.Lng):
		return routeResolverRef{}, errRoutePointRef
	case err != nil:
		return routeResolverRef{}, err
	}
	return place, nil
}

// placeAreas are the areas somebody must be able to read to use a place of a
// source. Public places and coordinates from the call need none.
var placeAreas = map[string]agent.ReadScope{routeRefSourceUserLocation: agent.ScopeRoutes}

func placeReadable(rights agent.AccessRights, source string) bool {
	area, own := placeAreas[source]
	return !own || rights.CanRead(area)
}

// loadReadablePlace also asks for the rights the call has now. A reference to
// a saved place carries its name and position. Without the right to saved
// places it is as unknown as one of another user.
func loadReadablePlace(ctx context.Context, deps *Deps, raw string) (routeResolverRef, error) {
	place, err := loadPlace(deps, raw)
	if err != nil {
		return routeResolverRef{}, err
	}
	if !placeReadable(agent.AccessRightsFrom(ctx), place.Source) {
		return routeResolverRef{}, errRoutePointRef
	}
	return place, nil
}

// resolveRoutePoint returns the place of a named point: exactly one
// non-empty reference or both coordinates.
func resolveRoutePoint(ctx context.Context, deps *Deps, point routePoint) (routeResolverRef, error) {
	ref := strings.TrimSpace(point.Ref)
	switch {
	case ref != "" && point.Lat == nil && point.Lng == nil:
		return loadReadablePlace(ctx, deps, ref)
	case ref != "" || point.Lat == nil || point.Lng == nil:
		if !deps.handsOutReferences() {
			return routeResolverRef{}, errRoutePointCoordinates
		}
		return routeResolverRef{}, errRoutePointForm
	case !validLatLng(*point.Lat, *point.Lng):
		return routeResolverRef{}, errRoutePointRange
	}
	return coordinatePoint(*point.Lat, *point.Lng), nil
}

func coordinatePoint(lat, lng float64) routeResolverRef {
	return routeResolverRef{
		Kind: "coordinate", Source: routeRefSourceUser, GeometryKind: geosearch.GeometryPoint,
		Name: "coordinate", Lat: lat, Lng: lng,
	}
}

// namedRoutePoint is a point with its place in the arguments ("via[1]").
type namedRoutePoint struct {
	field string
	point routePoint
}

func namedRoutePoints(field string, points []routePoint) []namedRoutePoint {
	out := make([]namedRoutePoint, len(points))
	for i, p := range points {
		out[i] = namedRoutePoint{field: fmt.Sprintf("%s[%d]", field, i), point: p}
	}
	return out
}

func namedRouteRefs(field string, refs []string) []namedRoutePoint {
	points := make([]routePoint, len(refs))
	for i, ref := range refs {
		points[i].Ref = ref
	}
	return namedRoutePoints(field, points)
}

// resolveNamedRoutePoints resolves all points of a call. One that cannot be
// used stops the call, it is never skipped.
func resolveNamedRoutePoints(ctx context.Context, deps *Deps, points []namedRoutePoint) ([]routeResolverRef, error) {
	if len(points) > maxRoutePoints {
		return nil, agent.ToolInputError(fmt.Sprintf("use at most %d points in total", maxRoutePoints))
	}
	out := make([]routeResolverRef, len(points))
	for i, p := range points {
		resolved, err := resolveRoutePoint(ctx, deps, p.point)
		if err != nil {
			return nil, inField(p.field, err)
		}
		out[i] = resolved
	}
	return out, nil
}

// resolveNear returns the reference point of a place search, nil
// without one. A point that cannot be used stops the search.
func resolveNear(ctx context.Context, deps *Deps, point *routePoint) (*geosearch.Point, error) {
	if point == nil {
		return nil, nil
	}
	resolved, err := resolveRoutePoint(ctx, deps, *point)
	if err != nil {
		return nil, inField("near", err)
	}
	return &geosearch.Point{Lat: resolved.Lat, Lng: resolved.Lng}, nil
}

// maxRetiredNames bounds the arguments one refusal names.
const maxRetiredNames = 3

// retiredInputs answers a call that still names arguments which never had an
// effect and are no longer offered. A dot leads into an object.
func retiredInputs(retired ...string) func(json.RawMessage) agent.ToolInputError {
	return func(args json.RawMessage) agent.ToolInputError { return retiredInputError(args, retired) }
}

func correctRouteFeature(args json.RawMessage) agent.ToolInputError {
	var in struct {
		Kind string `json:"feature_kind"`
	}
	if json.Unmarshal(args, &in) == nil && slices.Contains(unsupportedFeatureKinds, in.Kind) {
		return errUnsupportedFeatureKind
	}
	return retiredInputError(args, []string{"relation"})
}

func retiredInputError(args json.RawMessage, retired []string) agent.ToolInputError {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return ""
	}
	var named []string
	for _, field := range retired {
		in, name := fields, field
		if object, inner, ok := strings.Cut(field, "."); ok {
			in, name = nil, inner
			_ = json.Unmarshal(fields[object], &in)
		}
		if _, ok := in[name]; ok {
			named = append(named, field)
		}
	}
	if len(named) == 0 {
		return ""
	}
	if len(named) > maxRetiredNames {
		named = append(named[:maxRetiredNames], "...")
	}
	return agent.ToolInputError("not supported: " + strings.Join(named, ", ") + "; tell the user before going on without")
}
