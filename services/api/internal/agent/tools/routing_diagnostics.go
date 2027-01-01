package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

const defaultMaxDirectRouteLegM = 100000

type analyzeRoutePointsArgs struct {
	Points []routePoint `json:"points"`
	Intent string       `json:"intent,omitempty"`
}

type getRoutingCoverageArgs struct {
	PlaceRefs   []string     `json:"place_refs,omitempty"`
	FeatureRefs []string     `json:"feature_refs,omitempty"`
	Points      []routePoint `json:"points,omitempty"`
	BBox        *routeBBox   `json:"bbox,omitempty"`
	ProfileKey  string       `json:"profile_key,omitempty"`
	Intent      string       `json:"intent,omitempty"`
}

func executeAnalyzeRoutePoints(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args analyzeRoutePointsArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode analyze_route_points args: %w", err)
	}
	if len(args.Points) < 2 {
		return nil, agent.ToolInputError("points must contain at least 2 entries")
	}
	points, err := resolveNamedRoutePoints(ctx, deps, namedRoutePoints("points", args.Points))
	if err != nil {
		return nil, err
	}
	limit := float64(maxDirectRouteLegM())
	legs := make([]map[string]any, 0, len(points)-1)
	total, longest, suggested := 0.0, 0.0, 0
	for i := range len(points) - 1 {
		d := legDistance(points[i], points[i+1])
		total += d
		longest = max(longest, d)
		suggested += waypointsForLeg(d, limit)
		legs = append(legs, map[string]any{
			"from":                     routeLegPoint(points[i]),
			"to":                       routeLegPoint(points[i+1]),
			"straight_line_distance_m": d,
		})
	}
	status := "ok"
	if longest > limit {
		status = "requires_waypoints"
	}
	intent := defaultString(args.Intent, "distance_only")
	result := map[string]any{
		"intent":                             intent,
		"legs":                               legs,
		"total_straight_line_m":              total,
		"max_leg_m":                          longest,
		"max_direct_leg_m":                   limit,
		"long_route_status":                  status,
		"suggested_intermediate_point_count": suggested,
	}
	switch intent {
	case "direct_route":
		result["direct_planning"], err = directPointsDiagnosis(ctx, deps, points)
	case "goal_route":
		result["goal_planning"], err = goalDiagnosis(ctx, deps, points, legFrames(points))
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

func routeLegPoint(point routeResolverRef) map[string]any {
	out := map[string]any{
		"ref_name": point.Name,
		"source":   point.Source,
		"lat":      point.Lat,
		"lng":      point.Lng,
	}
	markOrientation(out, point)
	return out
}

func maxDirectRouteLegM() int {
	raw := strings.TrimSpace(os.Getenv("SKADIA_AGENT_MAX_DIRECT_LEG_M"))
	if raw == "" {
		return defaultMaxDirectRouteLegM
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return defaultMaxDirectRouteLegM
	}
	return v
}

// planningDiagnosis says whether planning is blocked. Without a block it
// only says that the data is there: that does not make a route certain.
func planningDiagnosis(block *routeBlock, present map[string]any) map[string]any {
	if block != nil {
		return block.result()
	}
	out := map[string]any{"status": "data_present", "route_guaranteed": false}
	maps.Copy(out, present)
	return out
}

// directPointsDiagnosis runs the checks of the direct tools that need no
// profile.
func directPointsDiagnosis(ctx context.Context, deps *Deps, points []routeResolverRef) (map[string]any, error) {
	if block := placePointBlock(points); block != nil {
		return block.result(), nil
	}
	if block := longLegBlock(points); block != nil {
		return block.result(), nil
	}
	return directAreaDiagnosis(ctx, deps, legFrames(points))
}

func directAreaDiagnosis(ctx context.Context, deps *Deps, frames []routeBBox) (map[string]any, error) {
	segments, block, err := checkDirectSegments(ctx, deps, frames)
	if err != nil {
		return nil, err
	}
	return planningDiagnosis(block, map[string]any{"segment_version_check": segments.versionCheck()}), nil
}

func goalDiagnosis(ctx context.Context, deps *Deps, points []routeResolverRef, frames []routeBBox) (map[string]any, error) {
	block, err := goalBlock(ctx, deps, points, frames)
	if err != nil {
		return nil, err
	}
	return planningDiagnosis(block, nil), nil
}

// goalBlock checks what a round trip suggestion needs: the suggestion search
// and its local graph under the frames.
func goalBlock(ctx context.Context, deps *Deps, points []routeResolverRef, frames []routeBBox) (*routeBlock, error) {
	if block := placePointBlock(points); block != nil {
		return block, nil
	}
	if deps == nil || deps.RouteGoalSuggester == nil {
		return suggestionUnavailableBlock(), nil
	}
	cells, block := routeCells(frames)
	if block != nil {
		return block, nil
	}
	graph, err := checkGraphTiles(ctx, deps, cells)
	if err != nil {
		return nil, err
	}
	return graphBlock(graph), nil
}

func suggestionUnavailableBlock() *routeBlock {
	return &routeBlock{reason: "suggestion_unavailable", nextStep: "use_plan_route_between"}
}

// coverageArea is the checked geometry of a coverage call: points or a box.
type coverageArea struct {
	points []routeResolverRef
	bbox   *routeBBox
}

func (a coverageArea) empty() bool { return a.bbox == nil && len(a.points) == 0 }

func (a coverageArea) frame() routeBBox {
	if a.bbox != nil {
		return *a.bbox
	}
	return pointsFrame(a.points...)
}

func resolveCoverageArea(ctx context.Context, deps *Deps, args getRoutingCoverageArgs) (coverageArea, error) {
	named := namedRouteRefs("place_refs", args.PlaceRefs)
	named = append(named, namedRouteRefs("feature_refs", args.FeatureRefs)...)
	named = append(named, namedRoutePoints("points", args.Points)...)
	if args.BBox != nil && len(named) > 0 {
		return coverageArea{}, agent.ToolInputError("use either bbox or points, not both")
	}
	if err := checkOptionalBBox(args.BBox); err != nil {
		return coverageArea{}, err
	}
	points, err := resolveNamedRoutePoints(ctx, deps, named)
	if err != nil {
		return coverageArea{}, err
	}
	return coverageArea{points: points, bbox: args.BBox}, nil
}

func executeGetRoutingCoverage(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args getRoutingCoverageArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_routing_coverage args: %w", err)
	}
	area, err := resolveCoverageArea(ctx, deps, args)
	if err != nil {
		return nil, err
	}
	return routingCoverage(ctx, deps, userID, area, args.ProfileKey, defaultString(args.Intent, "diagnostics"))
}

// routingCoverage reports which local data lies under an area. For a direct
// route between points that is what lies under the legs, otherwise the whole
// extent.
func routingCoverage(ctx context.Context, deps *Deps, userID string, area coverageArea, profileKey, intent string) (map[string]any, error) {
	profile, err := diagnoseProfile(ctx, deps, userID, profileKey, intentUse(intent))
	if err != nil {
		return nil, err
	}
	if area.empty() {
		return map[string]any{
			"intent": intent, "profile": profile.status, "status": "not_checked",
			"reason": "no_points_or_bbox", "next_step": "give_points_or_a_bbox",
		}, nil
	}
	frames := []routeBBox{area.frame()}
	legs := intent == "direct" && len(area.points) > 1
	if legs {
		if block := longLegBlock(area.points); block != nil {
			return block.result(), nil
		}
		frames = legFrames(area.points)
	}
	cells, block := routeCells(frames)
	if block != nil {
		return block.result(), nil
	}
	segments, err := checkSegments(ctx, deps, cells)
	if err != nil {
		return nil, err
	}
	graph, err := checkGraphTiles(ctx, deps, cells)
	if err != nil {
		return nil, err
	}
	elevation, err := checkElevationCells(ctx, deps, cells)
	if err != nil {
		return nil, err
	}
	layers, layerGaps, err := checkCoverageLayers(ctx, deps, cells)
	if err != nil {
		return nil, err
	}
	layerSummary := layers.summary()
	if len(layerGaps) > 0 {
		layerSummary["layers_with_gaps"] = layerGaps
	}

	direct, goal := segmentBlock(segments), graphBlock(graph)
	if deps == nil || deps.RouteGoalSuggester == nil {
		goal = suggestionUnavailableBlock()
	}
	direct, goal = cmp.Or(profile.direct, direct), cmp.Or(profile.goal, goal)
	if point := placePointBlock(area.points); point != nil {
		direct, goal = point, point
	}
	extent, present := "whole_area", map[string]any{"segment_version_check": segments.versionCheck()}
	if legs {
		extent = "legs"
	} else if len(area.points) > 1 {
		present["leg_lengths"] = "not_checked"
	}
	return map[string]any{
		"intent":          intent,
		"extent":          extent,
		"cells":           len(cells),
		"check_depth":     "local_files",
		"profile":         profile.status,
		"place_search":    placeSearchCoverage(ctx, deps, area.frame()),
		"segments":        segments.summary(),
		"route_graph":     graph.summary(),
		"elevation":       elevation.summary(),
		"coverage_layers": layerSummary,
		"direct_planning": profile.plan(profileUseDirect, planningDiagnosis(direct, present)),
		"goal_planning":   profile.plan(profileUseRoundTrip, planningDiagnosis(goal, nil)),
	}, nil
}

// placeSearchCoverage reports which areas with map data overlap the frame.
// Overlapping says nothing about how complete the map data is there.
//
// The areas are read with the service pool (a fixed query without user
// input): the read-only role has no access to the area tables.
func placeSearchCoverage(ctx context.Context, deps *Deps, frame routeBBox) map[string]any {
	if deps == nil || deps.DB == nil || deps.DB.Pool == nil {
		return map[string]any{"status": "unknown"}
	}
	areas, err := geodata.ListAreas(ctx, deps.DB.Pool)
	if err != nil {
		slog.Warn("routing coverage: reading the geodata areas failed", "error", err)
		return map[string]any{"status": "unknown"}
	}
	return mapDataCoverage(areas, frame)
}

func mapDataCoverage(areas []geodata.Area, frame routeBBox) map[string]any {
	areas = slices.DeleteFunc(slices.Clone(areas), func(a geodata.Area) bool {
		return !areaIntersects(a, frame) || !a.MapDataAvailable()
	})
	if len(areas) == 0 {
		return map[string]any{"status": "no_map_data"}
	}
	slices.SortFunc(areas, func(x, y geodata.Area) int {
		return strings.Compare(x.Label+"\x00"+x.ID, y.Label+"\x00"+y.ID)
	})
	out := map[string]any{
		"status":       "overlaps_map_data",
		"completeness": "unknown",
		"region_count": len(areas),
	}
	regions := make([]map[string]any, 0, maxRouteExamples)
	for _, a := range areas[:min(len(areas), maxRouteExamples)] {
		regions = append(regions, publicArea(a))
	}
	out["regions"] = regions
	if len(areas) > maxRouteExamples {
		out["more_regions"] = true
	}
	return out
}

func areaIntersects(a geodata.Area, bbox routeBBox) bool {
	return a.BBox.MaxLat >= bbox.MinLat && a.BBox.MinLat <= bbox.MaxLat &&
		a.BBox.MaxLon >= bbox.MinLng && a.BBox.MinLon <= bbox.MaxLng
}

// publicArea is what every user may see of an area: its label and kind, the
// box rounded outward to whole degrees and the date of the map data; the id
// only for a catalogue region, never the exact box.
func publicArea(a geodata.Area) map[string]any {
	cells := a.BBox.Outward()
	row := map[string]any{
		"label": a.Label,
		"kind":  a.Kind,
		"cells": map[string]any{"min_lat": cells.MinLat, "min_lng": cells.MinLon, "max_lat": cells.MaxLat, "max_lng": cells.MaxLon},
	}
	if a.Kind == geodata.AreaKindCatalog {
		row["region_id"] = a.ID
	}
	if a.OSMSourceTimestamp != nil {
		row["data_date"] = a.OSMSourceTimestamp.UTC().Format(time.RFC3339)
	}
	return row
}

// intentUse is the kind of planning a coverage check was asked about, "" for
// none in particular.
func intentUse(intent string) profileUse {
	switch intent {
	case "direct":
		return profileUseDirect
	case "round_trip", "goal":
		return profileUseRoundTrip
	default:
		return ""
	}
}

// profileDiagnosis says what a named profile can be used for.
type profileDiagnosis struct {
	status       map[string]any
	direct, goal *routeBlock
	// other is the kind of planning the profile is not made for. That is
	// nothing to repair, so it is no block.
	other profileUse
	// instead says what to do when other is the kind asked about.
	instead *routeBlock
}

// plan says that the profile is not made for a kind of planning, otherwise
// what was found for it.
func (d profileDiagnosis) plan(use profileUse, found map[string]any) map[string]any {
	if d.other != use {
		return found
	}
	row := map[string]any{}
	if d.instead != nil {
		row = d.instead.result()
	}
	row["status"], row["reason"] = "not_applicable", profileNotFor(use)
	return row
}

// diagnoseProfile looks at the profile of a diagnosis. The own profiles belong
// to the planning area: without the right to it only the profiles of the
// installation are looked up.
func diagnoseProfile(ctx context.Context, deps *Deps, userID, key string, asked profileUse) (profileDiagnosis, error) {
	if strings.TrimSpace(key) == "" {
		return profileDiagnosis{status: map[string]any{"status": "not_supplied"}}, nil
	}
	personal := agent.AccessRightsFrom(ctx).CanRead(agent.ScopePlanning)
	profiles := directRoutingProfiles(ctx, deps)
	if personal {
		var err error
		if profiles, err = loadRoutingProfiles(ctx, deps, userID); err != nil {
			return profileDiagnosis{}, err
		}
	}
	if _, block := profiles.find(key); block != nil && !personal {
		return profileDiagnosis{status: map[string]any{"status": "not_checked", "reason": "no_right_to_routing_profiles"}}, nil
	}
	return profiles.diagnose(key, asked), nil
}

// diagnose says what the profile of a key or name can be used for. asked is
// the kind of planning in question, "" for both.
func (ps routingProfiles) diagnose(key string, asked profileUse) profileDiagnosis {
	profile, block := ps.find(key)
	named := []routingProfile{profile}
	if block != nil {
		if named = ps.named(key); len(named) == 0 {
			return profileDiagnosis{status: block.result(), direct: block, goal: block}
		}
	}
	var out profileDiagnosis
	_, out.direct = ps.choose(key, profileUseDirect)
	_, out.goal = ps.choose(key, profileUseRoundTrip)
	suits := func(use profileUse) bool {
		return slices.ContainsFunc(named, func(p routingProfile) bool { return p.suits(use) })
	}
	direct, goal := suits(profileUseDirect), suits(profileUseRoundTrip)
	switch {
	case direct && !goal:
		out.other = profileUseRoundTrip
	case goal && !direct:
		out.other = profileUseDirect
	}
	if asked != "" && asked == out.other {
		out.instead = ps.unsuitedBlock(named[0], asked)
	}
	switch {
	case block == nil:
		out.status = map[string]any{"status": "ok", "key": profile.key, "engine": profile.engine(), "base_profile": profile.baseProfile, "suited_for": append([]profileUse{}, profile.uses...)}
	case out.instead != nil || !direct && !goal:
		// Which of them is meant does not matter: none can be used.
		out.status = ps.unsuitedBlock(named[0], cmp.Or(asked, profileUseDirect)).result()
	default:
		out.status = block.result()
	}
	return out
}
