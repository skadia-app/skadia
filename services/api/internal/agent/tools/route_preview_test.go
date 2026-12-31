package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// serviceLine is an answer of the routing service with one line.
func serviceLine(coordinates, properties string) string {
	return `{"type":"FeatureCollection","features":[{"type":"Feature","geometry":{"type":"LineString","coordinates":` + coordinates + `},"properties":` + properties + `}]}`
}

func positionsAt(positions ...[2]float64) []routeResolverRef {
	out := make([]routeResolverRef, len(positions))
	for i, p := range positions {
		out[i] = coordinatePoint(p[1], p[0])
	}
	return out
}

var syntheticDirect = directRoute{profile: routingProfile{key: "synthetic", label: "Synthetic", baseProfile: "synthetic"}, versionCheck: "open"}

func calculate(t *testing.T, deps *Deps, raw string, points []routeResolverRef) (*routeAnswer, error) {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	route, err := readServiceRoute(result)
	if err != nil {
		return nil, err
	}
	return answerRoute(deps, syntheticDirect, points, route)
}

// The line has 111 m between its positions.
const (
	shortLine  = `[[11,48,500],[11,48.001,510],[11,48.002,505],[11,48.003,520]]`
	shortSums  = `{"track-length":"340","filtered ascend":"20","filtered descend":"4"}`
	thereBack  = `[[11,48,500],[11,48.001,510],[11,48.002,505],[11,48.001,510],[11,48,500]]`
	backSums   = `{"track-length":"446","filtered ascend":"20","filtered descend":"20"}`
	flatLine   = `[[11,48],[11,48.001],[11,48.002],[11,48.003]]`
	shortStart = 48.0
	shortEnd   = 48.003
)

func TestRouteAnswer(t *testing.T) {
	ends := positionsAt([2]float64{11, shortStart}, [2]float64{11, shortEnd})
	via := func(lat ...float64) []routeResolverRef {
		points := []routeResolverRef{ends[0]}
		for _, l := range lat {
			points = append(points, coordinatePoint(l, 11))
		}
		return append(points, ends[1])
	}
	for name, tc := range map[string]struct {
		raw      string
		points   []routeResolverRef
		obstacle routeObstacle
		want     string
	}{
		"complete":            {serviceLine(shortLine, shortSums), ends, "", `"line_point_count":4,"distance_m":333.6,"ascent_m":20,"descent_m":4,"saveable":true`},
		"native names":        {serviceLine(flatLine, `{"distance_m":340,"ascent_m":0,"descent_m":7}`), ends, "", `"distance_m":340,"ascent_m":0,"descent_m":7,"saveable":true`},
		"descent from ends":   {serviceLine(shortLine, `{"track-length":"340","filtered ascend":"22"}`), ends, "", `"ascent_m":22,"descent_m":2,"computed_from_line":["descent_m"]`},
		"climb from ends":     {serviceLine(shortLine, `{"track-length":"340","filtered descend":"3"}`), ends, "", `"ascent_m":23,"descent_m":3,"computed_from_line":["ascent_m"]`},
		"climb left out":      {serviceLine(shortLine, `{"track-length":"340","filtered ascend":"0"}`), ends, "", `"ascent_m":0,"descent_m":0,`},
		"at sea level":        {serviceLine(`[[11,48,0],[11,48.001,1],[11,48.003,0]]`, `{"track-length":"334"}`), ends, "", `"ascent_m":1,"descent_m":1`},
		"zero everywhere":     {serviceLine(`[[11,48,0],[11,48.001,0],[11,48.003,0]]`, `{"track-length":"334","filtered ascend":"0"}`), ends, obstacleElevation, `"ascent_m":0,"saveable":false`},
		"marker as a height":  {serviceLine(`[[11,48,500],[11,48.001,-9999],[11,48.003,520]]`, `{"track-length":"334","filtered ascend":"20"}`), ends, obstacleElevation, ``},
		"other length":        {serviceLine(shortLine, `{"track-length":"350","filtered ascend":"20"}`), ends, obstacleDistance, `"distance_m":350`},
		"length of another":   {serviceLine(flatLine, `{"distance_m":90000000,"ascent_m":0,"descent_m":7}`), ends, obstacleDistance, ``},
		"broken length":       {serviceLine(shortLine, `{"track-length":"-1","filtered ascend":"20"}`), ends, obstacleDistance, `"distance_m":333.6`},
		"broken climb":        {serviceLine(shortLine, `{"track-length":"340","filtered ascend":"x"}`), ends, obstacleElevation, `"distance_m":340,"saveable":false`},
		"length from line":    {serviceLine(shortLine, `{}`), ends, "", `"distance_m":333.6,"ascent_m":25,"descent_m":5,"computed_from_line":["distance_m","ascent_m","descent_m"]`},
		"descent unknown":     {serviceLine(flatLine, `{"track-length":"340","filtered ascend":"20"}`), ends, obstacleElevation, `"ascent_m":20,"saveable":false`},
		"gap in the heights":  {serviceLine(`[[11,48,500],[11,48.001],[11,48.003,520]]`, `{"track-length":"340"}`), ends, obstacleElevation, ``},
		"broken sum":          {serviceLine(flatLine, `{"track-length":"340","filtered ascend":"-3","filtered descend":"4"}`), ends, obstacleElevation, `"descent_m":4`},
		"stop on the line":    {serviceLine(shortLine, shortSums), via(48.002), "", `"waypoint_count":3`},
		"stop beside it":      {serviceLine(shortLine, shortSums), via(48.0021), obstacleViaMissing, ``},
		"stops out of order":  {serviceLine(shortLine, shortSums), via(48.002, 48.001), obstacleViaMissing, ``},
		"stop at the start":   {serviceLine(shortLine, shortSums), via(48), obstacleViaMissing, ``},
		"stop passed twice":   {serviceLine(thereBack, backSums), positionsAt([2]float64{11, 48}, [2]float64{11, 48.001}, [2]float64{11, 48}), obstacleViaUnclear, ``},
		"turning point":       {serviceLine(thereBack, backSums), positionsAt([2]float64{11, 48}, [2]float64{11, 48.002}, [2]float64{11, 48}), "", ``},
		"both ways":           {serviceLine(thereBack, backSums), positionsAt([2]float64{11, 48}, [2]float64{11, 48.001}, [2]float64{11, 48.002}, [2]float64{11, 48.001}, [2]float64{11, 48}), "", `"waypoint_count":5`},
		"start beside":        {serviceLine(shortLine, shortSums), positionsAt([2]float64{11, 47.9999}, [2]float64{11, shortEnd}), "", `"start_offset_m":11.1`},
		"two lines":           {strings.Replace(serviceLine(shortLine, shortSums), `"features":[`, `"features":[{"type":"Feature","geometry":{"type":"LineString","coordinates":`+shortLine+`}},`, 1), ends, obstacleLines, `"line_point_count":8,"distance_m":667.2`},
		"line in parts":       {strings.Replace(serviceLine(`[`+shortLine+`]`, shortSums), "LineString", "MultiLineString", 1), ends, obstacleLines, `"distance_m":340`},
		"second source":       {strings.Replace(serviceLine(shortLine, shortSums), `{"type"`, `{"geometry":{},"type"`, 1), ends, obstacleLines, ``},
		"longer profile":      {serviceLine(shortLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"elevation_profile":[{"dist_m":0,"ele_m":1},{"dist_m":355,"ele_m":1}]}`), ends, obstacleDistance, `"distance_m":340`},
		"profile that fits":   {serviceLine(shortLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"elevation_profile":[{"dist_m":0,"ele_m":1},{"dist_m":340.4,"ele_m":null}]}`), ends, "", `"distance_m":340.4`},
		"way to the line":     {serviceLine(flatLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"approach_from":[[11,47.99],[11,48]]}`), ends, obstacleDistance, ``},
		"other total":         {serviceLine(flatLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"total_distance_m":360}`), ends, obstacleDistance, ``},
		"part beyond the end": {serviceLine(shortLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"segments":[{"from_idx":0,"to_idx":4}]}`), ends, obstacleDetails, ``},
		"parts overlap":       {serviceLine(shortLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"segments":[{"from_idx":0,"to_idx":2},{"from_idx":1,"to_idx":3}]}`), ends, obstacleDetails, ``},
		"profile runs back":   {serviceLine(shortLine, `{"distance_m":340,"ascent_m":1,"descent_m":1,"elevation_profile":[{"dist_m":0},{"dist_m":340},{"dist_m":300}]}`), ends, obstacleDetails, ``},
	} {
		t.Run(name, func(t *testing.T) {
			deps, _ := withReferences(&Deps{}, "user")
			answer, err := calculate(t, deps, tc.raw, tc.points)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(answer)
			if answer.SaveObstacle != tc.obstacle || answer.Saveable != (tc.obstacle == "") || answer.Saveable != (answer.PreviewToken != "") || !strings.Contains(string(raw), tc.want) {
				t.Errorf("answer = %s, want %q and %s", raw, tc.obstacle, tc.want)
			}
			if strings.Contains(string(raw), "LineString") || strings.Contains(string(raw), "sub_segments") {
				t.Errorf("answer holds the line: %s", raw)
			}
			if out := completedRead(&Tool{Name: "plan_route"}, answer); out.Outcome != agent.OutcomeSucceeded || out.ReasonCode != string(tc.obstacle) {
				t.Errorf("outcome %q, reason %q", out.Outcome, out.ReasonCode)
			}
		})
	}
}

// An answer without a usable line is a failed call, not a route.
func TestServiceAnswersWithoutRoute(t *testing.T) {
	for name, raw := range map[string]string{
		"nothing":         `{"type":"FeatureCollection","features":[]}`,
		"no geometry":     `{"features":[{"type":"Feature","properties":{"track-length":"1200"}}]}`,
		"straight line":   serviceLine(shortLine, `{"fallback":true,"distance_m":300}`),
		"one position":    serviceLine(`[[11,48],[11,48]]`, `{}`),
		"out of range":    serviceLine(`[[11,48],[11,98]]`, `{}`),
		"no number":       serviceLine(`[[11,48],["11",48.1]]`, `{}`),
		"short position":  serviceLine(`[[11,48],[11]]`, `{}`),
		"empty parts":     strings.Replace(serviceLine(`[]`, `{}`), "LineString", "MultiLineString", 1),
		"one broken part": strings.Replace(serviceLine(`[`+shortLine+`,[[1,2]]]`, `{}`), "LineString", "MultiLineString", 1),
	} {
		if answer, err := calculate(t, &Deps{}, raw, positionsAt([2]float64{11, 48}, [2]float64{11, 48.003})); err == nil {
			t.Errorf("%s: %+v", name, answer)
		}
	}
}

// Reaching a limit is allowed, one more is not. The answer tells the limit and
// still has the measures.
func TestRouteLimits(t *testing.T) {
	const metresPerDegree = 6371000 * math.Pi / 180
	line := func(points int, step float64) (string, []routeResolverRef) {
		coords := make([][]float64, points)
		for i := range coords {
			coords[i] = []float64{11, 40 + float64(i)*step}
		}
		raw, _ := json.Marshal(coords)
		return serviceLine(string(raw), fmt.Sprintf(`{"track-length":"%.0f","filtered ascend":"0","filtered descend":"0"}`, float64(points-1)*step*metresPerDegree)), positionsAt([2]float64{11, 40}, [2]float64(coords[points-1]))
	}
	for _, tc := range []struct {
		points   int
		lengthM  float64
		obstacle routeObstacle
		limit    map[string]float64
	}{
		{2000, 9000, "", nil},
		{2001, 9000, obstaclePoints, map[string]float64{"points": 2001, "max_points": 2000}},
		{3, 199_999.9, "", nil},
		{3, 200_010, obstacleLength, map[string]float64{"length_m": 200_010, "max_length_m": 200_000}},
	} {
		deps, _ := withReferences(&Deps{}, "user")
		raw, points := line(tc.points, tc.lengthM/metresPerDegree/float64(tc.points-1))
		answer, err := calculate(t, deps, raw, points)
		if err != nil {
			t.Fatal(err)
		}
		if answer.SaveObstacle != tc.obstacle || !reflect.DeepEqual(answer.SaveLimit, tc.limit) || answer.DistanceM != math.Round(tc.lengthM) || (answer.PreviewToken == "") != (tc.obstacle != "") {
			t.Errorf("%d points, %.1f m: %+v", tc.points, tc.lengthM, answer)
		}
	}
	for size, want := range map[routeLineSize]routeObstacle{
		{points: maxRouteGeometryVertices, lengthM: maxRouteGeometryLengthM, bytes: maxRouteGeometryBytes}: "",
		{bytes: maxRouteGeometryBytes + 1}: obstacleBytes,
	} {
		if got := size.obstacle(); got != want {
			t.Errorf("%+v: %q, want %q", size, got, want)
		}
	}
}

// savedRouteCase is shared with the test of the route planner, which reads the
// same answer with its own functions (savedAssistantRoute.test.ts).
type savedRouteCase struct {
	Points  [][2]float64    `json:"points"`
	Service json.RawMessage `json:"service"`
	Saved   json.RawMessage `json:"saved"`
}

// A saved route has the legs the route planner would have made of the answer.
func TestSavedRouteLegs(t *testing.T) {
	for _, name := range []string{"open", "loop"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", "planned_route", name+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var tc savedRouteCase
			if err := json.Unmarshal(raw, &tc); err != nil {
				t.Fatal(err)
			}
			kept := &memoryReferences{}
			answer, err := calculate(t, &Deps{services: &readServices{references: kept}}, string(tc.Service), positionsAt(tc.Points...))
			if err != nil || !answer.Saveable {
				t.Fatalf("answer = %+v, %v", answer, err)
			}
			preview := storedPreview(t, kept, answer.PreviewToken)
			// CreateRoute decides this by the same rule.
			if routing.IsT0FormCompliant(len(preview.Route.Segments), preview.Route.ElevationProfile) {
				preview.Route.RouteSchemaVersion = 1
			}
			got, _ := json.Marshal(preview.Route)
			for i, w := range preview.Route.Waypoints {
				got = []byte(strings.ReplaceAll(string(got), w.ID, fmt.Sprintf("point-%d", i)))
			}
			if os.Getenv("UPDATE_SAVED_ROUTES") != "" {
				tc.Saved = got
				out, _ := json.Marshal(tc)
				if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			var want, have any
			if json.Unmarshal(tc.Saved, &want) != nil || json.Unmarshal(got, &have) != nil || !reflect.DeepEqual(want, have) {
				t.Errorf("saved route = %s", got)
			}
		})
	}
}

func storedPreview(t *testing.T, kept *memoryReferences, token string) routePreview {
	t.Helper()
	var preview routePreview
	if err := json.Unmarshal(kept.payloads[string(database.RouteReferencePreview)+token].Payload, &preview); err != nil {
		t.Fatal(err)
	}
	return preview
}

// The preview binds what was asked for, also what the answer does not repeat.
func TestRoutePreviewBindsTheRequest(t *testing.T) {
	kept := &memoryReferences{}
	points := positionsAt([2]float64{11, 48}, [2]float64{11, 48.003})
	points[0].Name, points[0].Source = "Synthetic Depot", routeRefSourceUserLocation
	request := syntheticDirect
	request.params = map[string]string{"SAC_scale_limit": "2"}
	var result map[string]any
	_ = json.Unmarshal([]byte(serviceLine(shortLine, shortSums)), &result)
	route, err := readServiceRoute(result)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := answerRoute(&Deps{services: &readServices{references: kept}}, request, points, route)
	if err != nil {
		t.Fatal(err)
	}
	preview := storedPreview(t, kept, answer.PreviewToken)
	if preview.ProfileParams["SAC_scale_limit"] != "2" || preview.ProfileVersion != "filesystem:synthetic" ||
		!reflect.DeepEqual(preview.Points, []previewPoint{{"Synthetic Depot", routeRefSourceUserLocation}, {"", routeRefSourceUser}}) {
		t.Errorf("preview = %+v", preview)
	}
	if preview.Route.GeometryGeoJSON != `{"type":"LineString","coordinates":[[11,48],[11,48.001],[11,48.002],[11,48.003]]}` {
		t.Errorf("line = %s", preview.Route.GeometryGeoJSON)
	}
}

// The byte budget of all previews has to hold a useful number of them, also
// of the largest ones the geometry check allows.
func TestRoutePreviewPayloadSize(t *testing.T) {
	const budget = 128 << 20
	for _, tc := range []struct {
		name             string
		vertices, segs   int
		tagged, enriched bool
		maxBytes         int
	}{
		{"typical", 500, 10, false, false, 150 << 10},
		{"worst case", maxRouteGeometryVertices, 1, true, true, 1 << 20},
	} {
		kept := &memoryReferences{}
		raw, _ := json.Marshal(syntheticRoutePreviewResult(tc.vertices, tc.segs, tc.tagged, tc.enriched))
		answer, err := calculate(t, &Deps{services: &readServices{references: kept}}, string(raw), positionsAt([2]float64{11.123456, 47.123456}, [2]float64{12, 48}))
		if err != nil {
			t.Fatal(err)
		}
		size := len(kept.payloads[string(database.RouteReferencePreview)+answer.PreviewToken].Payload)
		t.Logf("%s: %d vertices take %d KiB", tc.name, tc.vertices, size>>10)
		if size == 0 || size > tc.maxBytes || budget/size < 100 {
			t.Errorf("%s: %d bytes, budget holds %d; %+v", tc.name, size, budget/max(size, 1), answer)
		}
	}
}

// Without the store a route is still shown, but says that it cannot be saved.
func TestRouteWithoutStoreIsShownWithoutKey(t *testing.T) {
	answer, err := calculate(t, &Deps{}, serviceLine(shortLine, shortSums), positionsAt([2]float64{11, 48}, [2]float64{11, 48.003}))
	if err != nil || answer.Saveable || answer.SaveObstacle != obstacleStore || answer.PreviewToken+answer.RouteLabel+answer.PreviewExpires != "" || answer.DistanceM != 333.6 {
		t.Fatalf("answer = %+v, %v", answer, err)
	}
}

// A preview with a saved place needs the right to it, like the place itself.
// Saving a route asks for every such right before anything else.
func TestPreviewNeedsTheRightsOfItsPlaces(t *testing.T) {
	deps, _ := withReferences(&Deps{}, "user")
	for source, area := range placeAreas {
		points := positionsAt([2]float64{11, 48}, [2]float64{11, 48.003})
		points[1].Source = source
		answer, err := calculate(t, deps, serviceLine(shortLine, shortSums), points)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadRoutePreview(deps, agent.AccessRights{}, answer.PreviewToken); err != agent.ErrRoutePreviewGone {
			t.Errorf("%s without rights: %v", source, err)
		}
		if _, ref, err := loadRoutePreview(deps, agent.AccessRightsFrom(reading(t.Context())), answer.PreviewToken); err != nil || ref.Label != answer.RouteLabel {
			t.Errorf("%s with rights: %v, %q", source, err, ref.Label)
		}
		if _, ok := toolRights["save_planned_route"].missing(agent.AccessRights{}, nil, false); ok || !slices.Contains(toolRights["save_planned_route"].Areas, area) {
			t.Errorf("save_planned_route does not need %s", area)
		}
	}
}

// A search along a preview needs its rights. A missing one for a place looks
// like a preview that is gone.
func TestSearchAlongPreviewNeedsItsRights(t *testing.T) {
	deps, _ := withReferences(&Deps{}, "user")
	points := positionsAt([2]float64{11, 48}, [2]float64{11, 48.003})
	points[0].Source = routeRefSourceUserLocation
	answer, err := calculate(t, deps, serviceLine(shortLine, shortSums), points)
	if err != nil {
		t.Fatal(err)
	}
	search := func(rights agent.AccessRights, args string) error {
		_, err := executeSearchPOIsOnRoute(agent.WithAccessRights(t.Context(), rights), deps, "user", json.RawMessage(args))
		return err
	}
	named := `{"preview_token":"` + answer.PreviewToken + `"}`
	if err := search(defaultRights().Without(agent.ScopeRoutes), named); err != agent.ErrRoutePreviewGone {
		t.Errorf("without routes: %v", err)
	}
	if err := search(defaultRights().Without(agent.ScopePlanning), named); !isAccessDenied(err) {
		t.Errorf("without planning: %v", err)
	}
	for _, args := range []string{`{}`, `{"preview_token":"` + answer.PreviewToken + `","route_geometry":"{}"}`} {
		if _, ok := errors.AsType[agent.ToolInputError](search(defaultRights(), args)); !ok {
			t.Errorf("%s is accepted", args)
		}
	}
	if err := search(defaultRights(), `{"preview_token":"`+answer.RouteLabel+`"}`); err != agent.ErrRoutePreviewGone {
		t.Errorf("label instead of the key: %v", err)
	}
}

func TestRouteCoordinateHasOneSpelling(t *testing.T) {
	for _, v := range []float64{0, -0.0000001, math.Copysign(0, -1)} {
		if got := routeCoordinate(v, v); got != "0.000000,0.000000" {
			t.Errorf("%v: %s", v, got)
		}
	}
	if got := routeCoordinate(-11.1234567, 48); got != "-11.123457,48.000000" {
		t.Error(got)
	}
}

// syntheticRoutePreviewResult builds a routing result shaped like the router
// output: a LineString with elevation, one segment per segEvery vertices with
// every optional tag set when tagged, a per-vertex elevation profile and,
// when withEnrichment, range lists for each enrichment key.
func syntheticRoutePreviewResult(vertices, segEvery int, tagged, withEnrichment bool) map[string]any {
	coords := make([]any, vertices)
	profile := make([]any, vertices)
	for i := range vertices {
		lng := 11.123456789012 + float64(i)*0.000731234567
		lat := 47.123456789012 + float64(i)*0.000412345678
		coords[i] = []any{lng, lat, 1234.5 + float64(i%300)}
		profile[i] = map[string]any{"dist_m": float64(i) * 71.534567891, "ele_m": 1234.5 + float64(i%300)}
	}
	var segments []any
	for from := 0; from < vertices-1; from += segEvery {
		to := min(from+segEvery, vertices-1)
		seg := map[string]any{
			"from_idx": from, "to_idx": to,
			"from_dist_m": float64(from) * 71.534567891, "to_dist_m": float64(to) * 71.534567891,
			"highway": "track", "surface": "gravel", "osm_way_id": int64(123456789 + from),
		}
		if tagged {
			for k, v := range map[string]string{
				"sac_scale": "mountain_hiking", "mtb_scale": "2", "tracktype": "grade3",
				"mtb_scale_uphill": "3", "via_ferrata_scale": "2", "trail_visibility": "good",
			} {
				seg[k] = v
			}
		}
		segments = append(segments, seg)
	}
	props := map[string]any{"segments": segments, "elevation_profile": profile, "distance_m": float64(vertices-1) * 71.534567891, "ascent_m": 900, "descent_m": 800}
	if withEnrichment {
		ranges := make([]any, 0, vertices/20)
		for i := 0; i+10 < vertices; i += 20 {
			ranges = append(ranges, []any{i, i + 10})
		}
		props["forest_pct"] = 42.5
		props["protected_pct"] = 12.25
		for _, key := range []string{"forest_ranges", "protected_ranges", "sac_ranges", "mtb_ranges", "vf_ranges", "vf_unknown_ranges"} {
			props[key] = ranges
		}
	}
	return map[string]any{
		"type":           "FeatureCollection",
		"routing_engine": "synthetic",
		"features": []any{map[string]any{
			"type":       "Feature",
			"geometry":   map[string]any{"type": "LineString", "coordinates": coords},
			"properties": props,
		}},
	}
}
