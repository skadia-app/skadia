package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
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
	GeometryKind string    `json:"geometry_kind,omitempty"`
	UserID       string    `json:"user_id,omitempty"`
	Name         string    `json:"name"`
	Lat          float64   `json:"lat"`
	Lng          float64   `json:"lng"`
	CreatedAt    time.Time `json:"created_at"`
}

// isOrientation reports whether the coordinates only show where a line or an
// area lies.
func (r routeResolverRef) isOrientation() bool {
	return r.GeometryKind == geosearch.GeometryLine || r.GeometryKind == geosearch.GeometryPolygon
}

const (
	// routeRefPrefix starts every reference a tool hands out for a place.
	routeRefPrefix = "route-ref:"
	// routeRefSourceUserLocation marks a reference to a saved place.
	routeRefSourceUserLocation = "user_location"
	// routeRefSourceUser marks coordinates given in the call.
	routeRefSourceUser = "user"
)

const routeResolverRefTTL = 30 * time.Minute

// Route resolver refs are process-local and small (a few hundred bytes).
// One search hands out up to maxRouteResolverCandidates refs, so a user may
// hold routeResolverRefMaxPerUser refs (that user's oldest is evicted first)
// and all users together routeResolverRefMaxEntries.
const (
	routeResolverRefMaxEntries = 16384
	routeResolverRefMaxPerUser = 256
)

var routeResolverRefCache = newExpiringTokenStore(expiringTokenStoreLimits[routeResolverRef]{
	TTL:         routeResolverRefTTL,
	MaxEntries:  routeResolverRefMaxEntries,
	MaxPerOwner: routeResolverRefMaxPerUser,
})

// Why a named point cannot be used. The texts reach the model, so they hold
// no value of the call.
var (
	errRoutePointForm  = errors.New("needs either one ref or both lat and lng")
	errRoutePointRange = errors.New("has coordinates out of range")
	// errRoutePointRef covers unknown, expired and foreign references and
	// ones without the right to read them alike.
	errRoutePointRef = errors.New("has a reference that is unknown or expired; resolve the place again")
)

// encodeRouteResolverRef stores ref and returns its opaque token. ownerID is
// the user the ref is handed to; it only bounds how many refs one user holds
// and is not checked on decode (user_location refs carry their own UserID).
func encodeRouteResolverRef(ownerID string, ref routeResolverRef) string {
	token := uuid.NewString()
	if ref.CreatedAt.IsZero() {
		ref.CreatedAt = time.Now()
	}
	routeResolverRefCache.Store(token, ownerID, ref)
	return routeRefPrefix + token
}

func decodeRouteResolverRef(raw string) (routeResolverRef, error) {
	token, ok := strings.CutPrefix(raw, routeRefPrefix)
	if !ok {
		return routeResolverRef{}, errRoutePointRef
	}
	parsedToken, err := uuid.Parse(token)
	if err != nil || parsedToken.String() != token {
		return routeResolverRef{}, errRoutePointRef
	}
	ref, ok := routeResolverRefCache.Load(token)
	if !ok {
		return routeResolverRef{}, errRoutePointRef
	}
	if time.Since(ref.CreatedAt) > routeResolverRefTTL {
		routeResolverRefCache.Delete(token)
		return routeResolverRef{}, errRoutePointRef
	}
	if !validLatLng(ref.Lat, ref.Lng) {
		return routeResolverRef{}, errRoutePointRef
	}
	return ref, nil
}

func decodeRouteResolverRefForUser(ctx context.Context, raw, userID string) (routeResolverRef, error) {
	ref, err := decodeRouteResolverRef(raw)
	if err != nil {
		return routeResolverRef{}, err
	}
	// A reference to a saved place carries its name and position. Without the
	// right to saved places it is as unknown as one of another user.
	if ref.Source == routeRefSourceUserLocation &&
		(userID == "" || ref.UserID != userID || !agent.AccessRightsFrom(ctx).CanRead(agent.ScopeRoutes)) {
		return routeResolverRef{}, errRoutePointRef
	}
	return ref, nil
}

// resolveRoutePointForUser returns the place of a named point: exactly one
// non-empty reference or both coordinates.
func resolveRoutePointForUser(ctx context.Context, point routePoint, userID string) (routeResolverRef, error) {
	ref := strings.TrimSpace(point.Ref)
	switch {
	case ref != "" && point.Lat == nil && point.Lng == nil:
		return decodeRouteResolverRefForUser(ctx, ref, userID)
	case ref != "" || point.Lat == nil || point.Lng == nil:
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
func resolveNamedRoutePoints(ctx context.Context, points []namedRoutePoint, userID string) ([]routeResolverRef, error) {
	if len(points) > maxRoutePoints {
		return nil, agent.ToolInputError(fmt.Sprintf("use at most %d points in total", maxRoutePoints))
	}
	out := make([]routeResolverRef, len(points))
	for i, p := range points {
		resolved, err := resolveRoutePointForUser(ctx, p.point, userID)
		if err != nil {
			return nil, agent.ToolInputError(p.field + " " + err.Error())
		}
		out[i] = resolved
	}
	return out, nil
}

// resolveNearForUser returns the reference point of a place search, nil
// without one. A point that cannot be used stops the search.
func resolveNearForUser(ctx context.Context, point *routePoint, userID string) (*geosearch.Point, error) {
	if point == nil {
		return nil, nil
	}
	resolved, err := resolveRoutePointForUser(ctx, *point, userID)
	if err != nil {
		return nil, agent.ToolInputError("near " + err.Error())
	}
	return &geosearch.Point{Lat: resolved.Lat, Lng: resolved.Lng}, nil
}

// retiredRouteInputs are arguments that never had an effect and are no
// longer offered. A call that still names one is told so. A dot leads into an
// object.
var retiredRouteInputs = map[string][]string{
	"geocode_place":                  {"bbox"},
	"plan_route_between":             {"constraints"},
	"resolve_route_feature":          {"relation"},
	"create_routing_profile_variant": {"activate_for", "intent", "name_hint"},
	"suggest_route_goal": {
		"end", "target_duration_min", "elevation_mode", "preferences", "landscape_prefs",
		"target_feature_refs", "near_feature_refs", "along_feature_refs", "avoid_feature_refs",
		"difficulty.max_via_ferrata", "difficulty.climbing_grade", "difficulty.difficulty_intent",
	},
}

// maxRetiredNames bounds the arguments one refusal names.
const maxRetiredNames = 3

func retiredRouteInputError(toolName string, args json.RawMessage) agent.ToolInputError {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return ""
	}
	if toolName == "resolve_route_feature" {
		var kind string
		if json.Unmarshal(fields["feature_kind"], &kind) == nil && slices.Contains(unsupportedFeatureKinds, kind) {
			return errUnsupportedFeatureKind
		}
	}
	var named []string
	for _, field := range retiredRouteInputs[toolName] {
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
