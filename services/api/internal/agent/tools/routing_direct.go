package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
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
	points, err := resolveNamedRoutePoints(ctx, named, userID)
	if err != nil {
		return nil, err
	}
	result, err := previewDirectRoute(ctx, deps, userID, directRouteRequest{points: points, profileKey: args.ProfileKey, params: args.ProfileParams})
	if err != nil || result["status"] == routeStatusBlocked {
		return result, err
	}
	names := make([]string, len(points))
	for i, p := range points {
		names[i] = p.Name
	}
	result["resolved_points"] = names
	if args.NameHint != "" {
		result["name_hint"] = args.NameHint
	}
	result["agent_tool"] = "plan_route_between"
	return result, nil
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
	profile      routingProfileToolItem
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
	profile, block, err := resolveDirectProfile(ctx, deps, userID, req.profileKey)
	if err != nil || block != nil {
		return directRoute{}, block, err
	}
	merged := routingProfileDefaultParams(profile)
	maps.Copy(merged, req.params)
	params, err := stringifyProfileParams(merged)
	if err == nil {
		params = brouterenrich.NormalizeWayTagProfileParams(params)
		err = routing.ValidateBRouterProfileParams(profile.BaseProfile, params)
	}
	if err != nil {
		return directRoute{}, &routeBlock{reason: "invalid_profile_params", nextStep: "use_params_from_list_routing_profiles"}, nil
	}
	requestURL, err := buildPlanRouteURL(routingServiceURL(deps), req.points, profile.BaseProfile, params)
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
	return directRoute{url: requestURL, profile: profile, versionCheck: segments.versionCheck()}, nil, nil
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

func resolveDirectProfile(ctx context.Context, deps *Deps, userID, key string) (routingProfileToolItem, *routeBlock, error) {
	profile, err := resolveRoutingProfileForPreview(ctx, deps, userID, key)
	if errors.Is(err, errRoutingProfileUnusable) {
		return routingProfileToolItem{}, unknownProfileBlock(), nil
	}
	return profile, nil, err
}

func unknownProfileBlock() *routeBlock {
	return &routeBlock{reason: "unknown_profile", nextStep: "choose_from_list_routing_profiles"}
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

func previewDirectRoute(ctx context.Context, deps *Deps, userID string, req directRouteRequest) (map[string]any, error) {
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
	// The service must not set the field a block is told apart by.
	delete(result, "status")
	result["preview"] = true
	result["segment_version_check"] = route.versionCheck
	addPreviewMeasures(result)
	result["profile_key"] = route.profile.Key
	result["routing_profile"] = route.profile.Label
	result["routing_engine"] = "brouter"
	attachRoutePreviewToken(userID, result, route.profile.Key, route.profile.BaseProfile, route.profile.ProfileVersion)
	return result, nil
}

// addPreviewMeasures lifts length and ascent out of the geometry, so that they
// remain when the geometry does not fit.
func addPreviewMeasures(result map[string]any) {
	features, _ := result["features"].([]any)
	if len(features) == 0 {
		return
	}
	feature, _ := features[0].(map[string]any)
	properties, _ := feature["properties"].(map[string]any)
	for from, to := range map[string]string{"track-length": "distance_m", "filtered ascend": "ascent_m"} {
		if v, err := strconv.ParseFloat(fmt.Sprint(properties[from]), 64); err == nil {
			result[to] = v
		}
	}
}

var errPlanRouteURLTooLong = errors.New("routing request URL too large")

func buildPlanRouteURL(baseURL string, points []routeResolverRef, profile string, params map[string]string) (string, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + "/brouter")
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", errors.New("routing service address cannot be used")
	}
	lonlats := make([]string, len(points))
	for i, p := range points {
		lonlats[i] = fmt.Sprintf("%.6f,%.6f", p.Lng, p.Lat)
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
