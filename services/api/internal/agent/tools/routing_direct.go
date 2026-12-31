package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/brouterenrich"
)

type planRouteArgs struct {
	Waypoints     [][]float64    `json:"waypoints"`
	Profile       string         `json:"profile,omitempty"`
	ProfileParams map[string]any `json:"profile_params,omitempty"`
}

type planRouteBetweenArgs struct {
	From          routePoint     `json:"from"`
	To            routePoint     `json:"to"`
	Via           []routePoint   `json:"via,omitempty"`
	ProfileKey    string         `json:"profile_key"`
	ProfileParams map[string]any `json:"profile_params,omitempty"`
	NameHint      string         `json:"name_hint,omitempty"`
}

func executePlanRoute(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args planRouteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode plan_route args: %w", err)
	}
	if err := validateWaypoints(args.Waypoints); err != nil {
		return nil, agent.ToolInputError(err.Error())
	}
	points := make([]routeResolverRef, len(args.Waypoints))
	for i, wp := range args.Waypoints {
		points[i] = coordinatePoint(wp[1], wp[0])
	}
	return previewDirectRoute(ctx, deps, userID, directRouteRequest{points: points, profileKey: args.Profile, params: args.ProfileParams})
}

func executePlanRouteBetween(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args planRouteBetweenArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode plan_route_between args: %w", err)
	}
	named := []namedRoutePoint{{field: "from", point: args.From}}
	named = append(named, namedRoutePoints("via", args.Via)...)
	named = append(named, namedRoutePoint{field: "to", point: args.To})
	points, err := resolveNamedRoutePoints(ctx, deps, named)
	if err != nil {
		return nil, err
	}
	result, err := previewDirectRoute(ctx, deps, userID, directRouteRequest{points: points, profileKey: args.ProfileKey, params: args.ProfileParams})
	if answer, ok := result.(*routeAnswer); ok {
		for _, p := range points {
			answer.ResolvedPoints = append(answer.ResolvedPoints, p.Name)
		}
		answer.NameHint = args.NameHint
	}
	return result, err
}

// directRouteRequest is what both direct tools ask for.
type directRouteRequest struct {
	points     []routeResolverRef
	profileKey string
	params     map[string]any
}

// directRoute is a request that passed every check.
type directRoute struct {
	url          string
	profile      routingProfile
	params       map[string]string
	versionCheck string
}

// checkDirectRoute runs the checks both direct tools share, cheapest first:
// the points, the legs, the profile with its parameters, then the local
// segments under every leg. The routing service is not asked.
func checkDirectRoute(ctx context.Context, deps *Deps, userID string, req directRouteRequest) (directRoute, *routeBlock, error) {
	if block := placePointBlock(req.points); block != nil {
		return directRoute{}, block, nil
	}
	if block := longLegBlock(req.points); block != nil {
		return directRoute{}, block, nil
	}
	profiles, err := loadRoutingProfiles(ctx, deps, userID)
	if err != nil {
		return directRoute{}, nil, err
	}
	profile, block := profiles.choose(req.profileKey, profileUseDirect)
	if block != nil {
		return directRoute{}, block, nil
	}
	params, err := stringifyProfileParams(req.params)
	if err == nil {
		params = brouterenrich.NormalizeWayTagProfileParams(params)
		err = routing.ValidateBRouterProfileParams(profile.key, params)
	}
	if err != nil {
		return directRoute{}, &routeBlock{reason: "invalid_profile_params", nextStep: "use_params_from_list_routing_profiles"}, nil
	}
	requestURL, err := buildPlanRouteURL(routingServiceURL(deps), req.points, profile.key, params)
	if errors.Is(err, errPlanRouteURLTooLong) {
		return directRoute{}, &routeBlock{reason: "request_too_large", nextStep: "use_fewer_waypoints_or_params"}, nil
	}
	if err != nil {
		return directRoute{}, nil, err
	}
	segments, block, err := checkDirectSegments(ctx, deps, legFrames(req.points))
	if err != nil || block != nil {
		return directRoute{}, block, err
	}
	return directRoute{url: requestURL, profile: profile, params: params, versionCheck: segments.versionCheck()}, nil, nil
}

// checkDirectSegments checks the segments under the frames.
func checkDirectSegments(ctx context.Context, deps *Deps, frames []routeBBox) (cellFindings, *routeBlock, error) {
	cells, block := routeCells(frames)
	if block != nil {
		return cellFindings{}, block, nil
	}
	segments, err := checkSegments(ctx, deps, cells)
	if err != nil {
		return cellFindings{}, nil, err
	}
	return segments, segmentBlock(segments), nil
}

// routingServiceURL is the address of the direct routing service, for the
// preview and for its status alike.
func routingServiceURL(deps *Deps) string {
	if deps != nil {
		if u := strings.TrimSpace(deps.BRouterURL); u != "" {
			return u
		}
	}
	return "http://brouter:17777"
}

// previewDirectRoute returns a block or a *routeAnswer.
func previewDirectRoute(ctx context.Context, deps *Deps, userID string, req directRouteRequest) (any, error) {
	route, block, err := checkDirectRoute(ctx, deps, userID, req)
	if err != nil {
		return nil, err
	}
	if block != nil {
		return block.result(), nil
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, route.url, nil)
	if err != nil {
		return nil, errors.New("routing service address cannot be used")
	}
	resp, err := routeHTTPClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("routing service: %w", outbound.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("routing service returned HTTP %d", resp.StatusCode)
	}
	body, err := readCappedBody(resp.Body, maxPlanRouteResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("routing service: %w", err)
	}
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil || result == nil {
		return nil, errors.New("routing service sent an unreadable answer")
	}
	brouterenrich.InjectWayTagEnrichment(result)
	calculated, err := readServiceRoute(result)
	if err != nil {
		return nil, err
	}
	return answerRoute(deps, route, req.points, calculated)
}

var errPlanRouteURLTooLong = errors.New("routing request URL too large")

func buildPlanRouteURL(baseURL string, points []routeResolverRef, profile string, params map[string]string) (string, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + "/brouter")
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", errors.New("routing service address cannot be used")
	}
	lonlats := make([]string, len(points))
	for i, p := range points {
		lonlats[i] = routeCoordinate(p.Lng, p.Lat)
	}
	q := u.Query()
	q.Set("lonlats", strings.Join(lonlats, "|"))
	q.Set("profile", profile)
	q.Set("format", "geojson")
	for k, v := range params {
		q.Set("profile:"+k, v)
	}
	u.RawQuery = q.Encode()
	if len(u.String()) > maxPlanRouteURLBytes {
		return "", errPlanRouteURLTooLong
	}
	return u.String(), nil
}

func validateWaypoints(waypoints [][]float64) error {
	if len(waypoints) < 2 {
		return errors.New("waypoints needs at least 2 entries")
	}
	if len(waypoints) > maxRoutePoints {
		return fmt.Errorf("use at most %d points in total", maxRoutePoints)
	}
	for i, wp := range waypoints {
		if len(wp) != 2 {
			return errors.New("waypoints must be [lng,lat] pairs")
		}
		if !validLatLng(wp[1], wp[0]) {
			return fmt.Errorf("waypoints[%d] has coordinates out of range", i)
		}
	}
	return nil
}
