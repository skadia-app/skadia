package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

var routeHTTPClient = &http.Client{Timeout: 30 * time.Second}

const (
	maxPlanRouteURLBytes      = 8192
	maxPlanRouteResponseBytes = 1 << 20
	maxRouteGeometryBytes     = 500_000
	maxRouteGeometryVertices  = 2_000
	maxRouteGeometryLengthM   = 200_000
	maxRoutePOIBufferM        = 5_000
)

type searchRoutesArgs struct {
	LocationName string   `json:"location_name,omitempty"`
	LocationRole string   `json:"location_role,omitempty"`
	ActivityID   string   `json:"activity_id,omitempty"`
	SportType    string   `json:"sport_type,omitempty"`
	SubType      *string  `json:"sub_type,omitempty"`
	IsElectric   *bool    `json:"is_electric,omitempty"`
	IsIndoor     *bool    `json:"is_indoor,omitempty"`
	IsVirtual    *bool    `json:"is_virtual,omitempty"`
	IsCommute    *bool    `json:"is_commute,omitempty"`
	CountryCodes []string `json:"country_codes,omitempty"`
	Days         *int     `json:"days,omitempty"`
	Limit        *int     `json:"limit,omitempty"`
}

type searchPOIsOnRouteArgs struct {
	RouteGeometry string `json:"route_geometry,omitempty"`
	PreviewToken  string `json:"preview_token,omitempty"`
	BufferM       *int   `json:"buffer_m,omitempty"`
	Category      string `json:"category,omitempty"`
	Limit         *int   `json:"limit,omitempty"`
}

type getIsochroneArgs struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
	// The schema allows whole numbers only, also written as 30.0.
	TimeMinutes float64 `json:"time_minutes"`
}

type queryCoverageArgs struct {
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Layers string  `json:"layers"`
}

func RegisterRouteTools(reg *Registry) {
	for _, tool := range RouteTools() {
		reg.Register(tool)
	}
}

func RouteTools() []*Tool {
	return []*Tool{
		{
			Name:  "search_routes",
			Group: GroupRouting,
			// Searches the routes of activities, not saved routes.
			Rights:      rightsIn(agent.ScopeActivities),
			ForeignText: ForeignTextNone,
			Input:       explained,
			Description: "Search activities by place or sport (default 365 days). Distance/ascent exclude lifts.",
			Permission:  PermissionRead,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"location_name":{"type":"string"},"location_role":{"type":"string","enum":["any","start","end"],"description":"Requires location_name. Default any. Start city/region or end city only (no end region)."},"activity_id":{"type":"string","format":"uuid"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}},"days":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":50}},"additionalProperties":false}`),
			IsUserOwned: true,
			ExecuteRead: executeSearchRoutes,
		},
		ListRoutingProfilesTool(),
		{
			Name:        "plan_route",
			Group:       GroupRouting,
			Rights:      rightsIn(agent.ScopePlanning),
			ForeignText: ForeignTextExternal,
			// Service status, place resolution, coverage and profiles come before planning.
			Requires:            []string{"get_agent_service_status", "resolve_route_feature", "get_routing_coverage", "list_routing_profiles"},
			Preview:             true,
			Input:               explained,
			Description:         "Preview a route between [lng,lat] waypoints via the configured routing service. Never pass the coordinates of a candidate marked orientation_only: ask for an access point. The profile must be a key from list_routing_profiles. This is read-only and never saves a route. The answer has the measures, whether the route can be saved, or why not, and a route_label that tells routes apart. It has no line and no way types; coverage percentages remain unavailable on this path.",
			ExternalDescription: "Calculate a route between [lng,lat] waypoints with the configured routing service. Take the coordinates of a place search only from a match with route_point lat_lng; for any other ask for an access point. The profile must be a key from list_routing_profiles. The answer has the measures and the line as GeoJSON geometry, no way types. The route is not stored and cannot be saved through this access.",
			InputSchema:         json.RawMessage(`{"type":"object","required":["waypoints","profile"],"properties":{"waypoints":{"type":"array","minItems":2,"maxItems":25,"items":{"type":"array","minItems":2,"maxItems":2,"items":{"type":"number"}}},"profile":{"type":"string"},"profile_params":{"type":"object","additionalProperties":{"type":["string","number","boolean"]}}},"additionalProperties":false}`),
			Permission:          PermissionRead,
			IsUserOwned:         false,
			ExecuteRead:         executePlanRoute,
			RunsAlone:           true,
			RequiredCapabilities: []string{
				capabilities.KeyRouting,
			},
		},
		{
			Name:                "search_pois_on_route",
			Group:               GroupRouting,
			Rights:              rightsIn(agent.ScopePublic),
			ForeignText:         ForeignTextExternal,
			Input:               explained,
			Description:         "Find shared OSM POIs along a planned route or a GeoJSON line. Pass exactly one of preview_token (the full route_preview_token of a planned route, never its label) and route_geometry.",
			ExternalDescription: "Find shared OSM POIs along a GeoJSON line, such as the geometry of a planned route. Pass it as text in route_geometry: LineString or MultiLineString with [lng,lat] points, at most 2000 points and 200 km.",
			InputSchema:         json.RawMessage(`{"type":"object","properties":{"preview_token":{"type":"string","format":"uuid"},"route_geometry":{"type":"string","maxLength":500000},"buffer_m":{"type":"integer","minimum":1,"maximum":5000},"category":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":50}},"additionalProperties":false}`),
			Permission:          PermissionRead,
			IsUserOwned:         false,
			ExecuteRead:         executeSearchPOIsOnRoute,
			RequiredCapabilities: []string{
				capabilities.KeyLocalPOISearch,
			},
		},
		{
			Name:        "get_isochrone",
			Group:       GroupRouting,
			Rights:      rightsIn(agent.ScopePublic),
			ForeignText: ForeignTextNone,
			Requires:    []string{"get_agent_service_status", "resolve_route_place"},
			Input:       explained,
			StrictArgs:  true,
			Description: "Estimate the area a one-way hike can reach from a coordinate, in km². 1 to 180 minutes, default 30. Hiking only, never cycling time. With each area, state the hiking profile and that time starts at the nearest network node, not counting the way there. The outline includes ground between paths and proves neither reachability of each point nor a return in time. Only the largest connected part counts: the area can be too small, miss the start or shrink with more time. truncated=true: only part was calculated; claim neither completeness nor a minimum. no_area and not_measurable have no size; never fill in one from earlier results.",
			InputSchema: json.RawMessage(`{"type":"object","required":["lat","lng"],"properties":{"lat":{"type":"number","minimum":-90,"maximum":90},"lng":{"type":"number","minimum":-180,"maximum":180},"time_minutes":{"type":"integer","minimum":1,"maximum":180}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: false,
			ExecuteRead: executeGetIsochrone,
			RunsAlone:   true,
			RequiredCapabilities: []string{
				capabilities.KeyIsochrone,
			},
		},
		{
			Name:        "query_coverage",
			Group:       GroupRouting,
			Rights:      rightsIn(agent.ScopePublic),
			ForeignText: ForeignTextNone,
			Input:       explained,
			Description: "Read raw coverage grid codes at one point. Name 1 to 8 layers, comma-separated: forest, landuse, water, protected, urbanization, river_proximity, noise, traffic, populate, industrial, mw_density, hw_density. The codes have no legend: never read 0 as proof that a feature is absent.",
			InputSchema: json.RawMessage(`{"type":"object","required":["lat","lon","layers"],"properties":{"lat":{"type":"number"},"lon":{"type":"number"},"layers":{"type":"string"}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: false,
			ExecuteRead: executeQueryCoverage,
			RequiredCapabilities: []string{
				capabilities.KeyCoverage,
			},
		},
		ResolveUserLocationTool(),
		GeocodePlaceTool(),
		ResolveRoutePlaceTool(),
		ResolveRouteFeatureTool(),
		GetRoutingCoverageTool(),
		AnalyzeRoutePointsTool(),
		GetAgentServiceStatusTool(),
		PlanRouteBetweenTool(),
		SuggestRouteGoalTool(),
	}
}

func executeSearchRoutes(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args searchRoutesArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode search_routes args: %w", err)
	}
	dates, err := args.period(accountToday(ctx, deps, userID))
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	err = withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		sql, params := buildSearchRoutesSQL(userID, args, dates, cal)
		rows, err = statisticsRows(ctx, tx, sql, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		compactDestination(row, row)
	}
	return map[string]any{"routes": rows}, nil
}

func executeSearchPOIsOnRoute(ctx context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
	var args searchPOIsOnRouteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode search_pois_on_route args: %w", err)
	}
	if args.RouteGeometry == "" && !deps.handsOutReferences() {
		return nil, errPreviewNoRefs
	}
	if (args.PreviewToken == "") == (args.RouteGeometry == "") {
		return nil, agent.ToolInputError("use exactly one of preview_token and route_geometry")
	}
	if args.PreviewToken != "" {
		if !deps.handsOutReferences() {
			return nil, errPreviewNoRefs
		}
		// The line itself needs no right, a route planned with the user's
		// profiles does.
		rights := agent.AccessRightsFrom(ctx)
		if !rights.CanRead(agent.ScopePlanning) {
			return nil, &agent.AccessDeniedError{Tool: "search_pois_on_route", Reason: agent.ToolUnavailableDisabledByUser, Areas: []agent.ReadScope{agent.ScopePlanning}}
		}
		preview, _, err := loadRoutePreview(deps, rights, args.PreviewToken)
		if err != nil {
			return nil, err
		}
		args.RouteGeometry = preview.Route.GeometryGeoJSON
	}
	sql, params, _, err := buildSearchPOIsOnRouteSQL(args)
	if err != nil {
		return nil, err
	}
	rows, err := queryRows(ctx, deps, sql, params...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"pois": rows, "count": len(rows)}, nil
}

func executeGetIsochrone(ctx context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
	const profile = "hiking"
	args := getIsochroneArgs{TimeMinutes: 30}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_isochrone args: %w", err)
	}
	if !validLatLng(args.Lat, args.Lng) {
		return nil, agent.ToolInputError("lat or lng is out of range")
	}
	if math.Abs(args.Lat) == 90 {
		return nil, agent.ToolInputError("lat at a pole is not supported")
	}
	if args.Lng == 180 {
		args.Lng = -180 // The network tiles know this meridian only as -180.
	}
	noRouter := FeatureUnavailableError{Tool: "get_isochrone", Capability: capabilities.KeyIsochrone, Reason: capabilities.ReasonMissingArtifacts}
	if deps == nil || deps.Isochrone == nil {
		return nil, noRouter
	}
	minutes := int(args.TimeMinutes)
	iso, err := deps.Isochrone(ctx, routing.IsochroneRequest{Lat: args.Lat, Lon: args.Lng, Profile: profile, Minutes: []int{minutes}})
	switch {
	case errors.Is(err, routing.ErrNoRouter):
		return nil, noRouter
	case errors.Is(err, routing.ErrNoStartNode):
		return map[string]any{"status": isochroneNoNetwork}, nil
	case err != nil:
		return nil, err
	}
	result := map[string]any{"profile": profile, "time_minutes": minutes, "status": "no_area", "truncated": iso.Truncated, "area_km2": nil}
	if len(iso.Bands) > 0 {
		km2, state, err := iso.Bands[0].MeasureArea()
		if err != nil {
			return nil, err
		}
		switch state {
		case routing.RingMeasured:
			result["status"], result["area_km2"] = "ok", km2
		case routing.RingNotMeasurable:
			result["status"] = "not_measurable"
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// isochroneNoNetwork says that no network node was found at the start. The
// reason is unknown: missing tiles and missing ways look the same.
const isochroneNoNetwork = "network_unavailable_at_start"

func executeQueryCoverage(ctx context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
	var args queryCoverageArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode query_coverage args: %w", err)
	}
	if !validLatLng(args.Lat, args.Lon) {
		return nil, agent.ToolInputError("lat and lon are out of range")
	}
	layers, err := coverage.ParseQueryLayers(args.Layers)
	if err != nil {
		return nil, agent.ToolInputError(fmt.Sprintf("layers takes 1 to %d of: %s", coverage.MaxQueryLayers, strings.Join(coverage.QueryLayers, ",")))
	}
	unavailable := map[string]any{"status": "unavailable", "reason": "coverage_unavailable", "next_step": "ask_admin_for_coverage_data"}
	if deps == nil || deps.CoverageAtPoint == nil {
		return unavailable, nil
	}
	values, loaded := deps.CoverageAtPoint(ctx, layers, args.Lat, args.Lon)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	codes := make(map[string]any, len(layers))
	unknown := make([]string, 0, len(layers))
	for _, layer := range layers {
		code, ok := values[layer]
		if !loaded || !ok || code == coverage.UnknownValue {
			unknown = append(unknown, layer)
			continue
		}
		codes[layer] = code
	}
	if len(codes) == 0 {
		return unavailable, nil
	}
	result := map[string]any{
		"status": "ok", "lat": args.Lat, "lon": args.Lon, "raw_codes": codes,
		"note": "raw codes without legend; 0 does not prove absence",
	}
	if len(unknown) > 0 {
		result["status"] = "partial"
		result["unknown_layers"] = unknown
	}
	return result, nil
}

func (args searchRoutesArgs) locationCondition(index int) string {
	start := fmt.Sprintf("(a.start_city ILIKE $%[1]d OR a.start_state ILIKE $%[1]d)", index)
	end := fmt.Sprintf("a.end_city ILIKE $%d", index)
	switch args.LocationRole {
	case "start":
		return start
	case "end":
		return end
	default:
		return "(" + start + " OR " + end + ")"
	}
}

// period also rejects arguments the query cannot use.
func (args searchRoutesArgs) period(today func() (time.Time, error)) (calendar.Range, error) {
	if args.LocationRole != "" && strings.TrimSpace(args.LocationName) == "" {
		return calendar.Range{}, agent.ToolInputError("location_role requires location_name")
	}
	if id := strings.TrimSpace(args.ActivityID); id != "" {
		if _, err := uuid.Parse(id); err != nil {
			return calendar.Range{}, agent.ToolInputError("activity_id must be a UUID")
		}
	}
	return periodWithStart("", "", clampIntPtr(args.Days, 365, 1, 36500), today)
}

// buildSearchRoutesSQL shows and selects the local day of each recording, like the
// list of activities.
func buildSearchRoutesSQL(userID string, args searchRoutesArgs, dates calendar.Range, cal database.OutingCalendar) (string, []any) {
	conditions, params := dayConditions(dates, []string{"a.user_id = $1"}, []any{userID})
	if strings.TrimSpace(args.LocationName) != "" {
		params = append(params, "%"+database.EscapeLike(args.LocationName)+"%")
		conditions = append(conditions, args.locationCondition(len(params)))
	}
	conditions, params = applyActivityFilters(conditions, params, ActivityFilters{
		TableAlias:   "a",
		SportType:    args.SportType,
		SubType:      args.SubType,
		IsElectric:   args.IsElectric,
		IsIndoor:     args.IsIndoor,
		IsVirtual:    args.IsVirtual,
		IsCommute:    args.IsCommute,
		CountryCodes: args.CountryCodes,
	})
	// period has checked the ID. The database does not read every form that Parse accepts.
	activityID, err := uuid.Parse(strings.TrimSpace(args.ActivityID))
	conditions = visibleUnlessNamed(conditions, err == nil)
	if err == nil {
		params = append(params, activityID)
		conditions = append(conditions, fmt.Sprintf("a.id = $%d::uuid", len(params)))
	}
	sql := "SELECT " + activityRowColumns("", "") + ", a.sport_type, a.sub_type, a.is_electric, a.is_indoor, a.is_virtual, " + commuteColumn(args.IsCommute) + ", to_char(local_day, 'YYYY-MM-DD') AS date, " +
		liftValuesSQL("distance_km", "net.net_distance_m", "a.distance_m", distanceThresholdM, "ROUND((%s / 1000.0)::numeric, 1)::float8") + ", " +
		activityAscent + " " +
		"FROM activities a " + activityNetJoin + cal.RecordingDayJoinSQL(&params) + " WHERE " + strings.Join(conditions, " AND ") + fmt.Sprintf(" ORDER BY a.started_at DESC LIMIT %d", clampIntPtr(args.Limit, 10, 1, 50))
	return sql, params
}

func validLatLng(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) &&
		!math.IsNaN(lng) && !math.IsInf(lng, 0) &&
		lat >= -90 && lat <= 90 &&
		lng >= -180 && lng <= 180
}

func readCappedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("response too large (max %d bytes)", maxBytes)
	}
	return body, nil
}

func buildSearchPOIsOnRouteSQL(args searchPOIsOnRouteArgs) (string, []any, int, error) {
	if err := validateRouteGeometry(args.RouteGeometry); err != nil {
		return "", nil, 0, agent.ArgumentError(err)
	}
	buffer := clampIntPtr(args.BufferM, 500, 1, maxRoutePOIBufferM)
	limit := clampIntPtr(args.Limit, 50, 1, 50)
	params := []any{args.RouteGeometry, buffer}
	sql, params := poiProximitySQL("ST_GeomFromGeoJSON($1)", params, args.Category, limit)
	return sql, params, limit, nil
}

func validateRouteGeometry(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("route geometry is required")
	}
	if len(raw) > maxRouteGeometryBytes {
		return fmt.Errorf("route geometry too large (max 500KB GeoJSON)")
	}
	var doc struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return fmt.Errorf("invalid route geometry GeoJSON: %w", err)
	}
	var count int
	var lengthM float64
	switch doc.Type {
	case "LineString":
		var line [][]float64
		if err := json.Unmarshal(doc.Coordinates, &line); err != nil {
			return fmt.Errorf("invalid LineString coordinates: %w", err)
		}
		n, meters, err := validateRouteLine(line)
		if err != nil {
			return err
		}
		count += n
		lengthM += meters
	case "MultiLineString":
		var lines [][][]float64
		if err := json.Unmarshal(doc.Coordinates, &lines); err != nil {
			return fmt.Errorf("invalid MultiLineString coordinates: %w", err)
		}
		for _, line := range lines {
			n, meters, err := validateRouteLine(line)
			if err != nil {
				return err
			}
			count += n
			lengthM += meters
		}
	default:
		return fmt.Errorf("route geometry must be LineString or MultiLineString")
	}
	if count < 2 {
		return fmt.Errorf("route geometry requires at least two coordinates")
	}
	if count > maxRouteGeometryVertices {
		return fmt.Errorf("route geometry has too many vertices (max %d)", maxRouteGeometryVertices)
	}
	if lengthM > maxRouteGeometryLengthM {
		return fmt.Errorf("route geometry too long (max %.0fm)", float64(maxRouteGeometryLengthM))
	}
	return nil
}

func validateRouteLine(line [][]float64) (int, float64, error) {
	if len(line) < 2 {
		return 0, 0, fmt.Errorf("route line requires at least two coordinates")
	}
	var lengthM float64
	var prev []float64
	for i, coord := range line {
		if len(coord) != 2 {
			return 0, 0, fmt.Errorf("route coordinate %d must be [lng,lat]", i)
		}
		lng, lat := coord[0], coord[1]
		if !validLatLng(lat, lng) {
			return 0, 0, fmt.Errorf("route coordinate %d out of range", i)
		}
		if prev != nil {
			lengthM += haversineMeters(prev[1], prev[0], lat, lng)
		}
		prev = coord
	}
	return len(line), lengthM, nil
}

func haversineMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusM = 6371000.0
	phi1 := lat1 * math.Pi / 180
	phi2 := lat2 * math.Pi / 180
	dPhi := (lat2 - lat1) * math.Pi / 180
	dLambda := (lng2 - lng1) * math.Pi / 180
	a := math.Sin(dPhi/2)*math.Sin(dPhi/2) +
		math.Cos(phi1)*math.Cos(phi2)*math.Sin(dLambda/2)*math.Sin(dLambda/2)
	return earthRadiusM * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

func stringifyProfileParams(params map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(params))
	for key, value := range params {
		switch v := value.(type) {
		case string:
			out[key] = v
		case float64, bool:
			out[key] = fmt.Sprint(v)
		default:
			return nil, fmt.Errorf("profile_params.%s must be string, number, or boolean", key)
		}
	}
	return out, nil
}
