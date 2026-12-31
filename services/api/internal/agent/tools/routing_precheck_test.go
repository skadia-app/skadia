package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// routeFileLog stands for the local routing files. Every file is there and
// readable unless absent, empty, broken, cut or of the wrong version
// says otherwise.
type routeFileLog struct {
	reads    []string
	absent   func(name string) bool
	empty    func(name string) bool
	broken   func(name string) bool
	wrong    func(name string) bool
	cut      func(name string) bool
	noLookup bool
	onRead   func()
}

func (l *routeFileLog) read(path string) string {
	name := filepath.Base(path)
	l.reads = append(l.reads, path)
	if l.onRead != nil {
		l.onRead()
	}
	return name
}

func (l *routeFileLog) files() *routeFiles {
	matches := func(rule func(string) bool, name string) bool { return rule != nil && rule(name) }
	return &routeFiles{
		size: func(path string) (int64, error) {
			switch name := l.read(path); {
			case matches(l.absent, name):
				return 0, fs.ErrNotExist
			case matches(l.empty, name):
				return 0, nil
			case matches(l.broken, name):
				return 0, errors.New("synthetic read error in /synthetic/private/dir")
			}
			return 1, nil
		},
		lookupVersion: func(string) (int, error) {
			if l.noLookup {
				return 0, fs.ErrNotExist
			}
			return 10, nil
		},
		checkSegment: func(path string, _ int) error {
			switch name := filepath.Base(path); {
			case matches(l.wrong, name):
				return &osm.SegmentVersionError{Got: 9, Want: 10}
			case matches(l.cut, name):
				return errors.New("synthetic header error in /synthetic/private/dir")
			}
			return nil
		},
	}
}

func (l *routeFileLog) deps(t *testing.T) *Deps {
	t.Helper()
	return &Deps{routeFiles: l.files(), BRouterProfilesDir: directProfilesDir(t, "hiking-mountain")}
}

func named(names ...string) func(string) bool {
	return func(name string) bool {
		for _, n := range names {
			if strings.HasPrefix(name, n) {
				return true
			}
		}
		return false
	}
}

func isSegment(path string) bool { return strings.HasSuffix(path, ".rd5") }

func inputError(t *testing.T, err error) string {
	t.Helper()
	input, ok := errors.AsType[agent.ToolInputError](err)
	if !ok {
		t.Fatalf("error = %v, want an input error", err)
	}
	return input.Error()
}

func pointsJSON(t *testing.T, coords ...[2]float64) string {
	t.Helper()
	points := make([]map[string]float64, len(coords))
	for i, c := range coords {
		points[i] = map[string]float64{"lat": c[0], "lng": c[1]}
	}
	raw, err := json.Marshal(points)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestRouteCellsCountEveryFrameOnceUpToTheLimit(t *testing.T) {
	box := func(minLat, minLng, maxLat, maxLng float64) routeBBox {
		return routeBBox{MinLat: minLat, MinLng: minLng, MaxLat: maxLat, MaxLng: maxLng}
	}
	for _, tc := range []struct {
		name   string
		frames []routeBBox
		cells  int
		reason string
	}{
		{"both edges count", []routeBBox{box(0, 0, 7, 7)}, 64, ""},
		{"one row more", []routeBBox{box(0, 0, 8, 7)}, 0, "area_too_large"},
		{"65 cells", []routeBBox{box(0, 0, 0, 64)}, 0, "area_too_large"},
		{"64 cells in a row", []routeBBox{box(0, 0, 0, 63)}, 64, ""},
		{"repeated frame", []routeBBox{box(0, 0, 7, 7), box(0, 0, 7, 7), box(1, 1, 2, 2)}, 64, ""},
		{"one cell more in a later frame", []routeBBox{box(0, 0, 7, 7), box(20, 20, 20, 20)}, 0, "area_too_large"},
		{"whole world", []routeBBox{box(-90, -180, 89.9, 179.9)}, 0, "area_too_large"},
		{"single point on a corner", []routeBBox{box(5, 5, 5, 5)}, 1, ""},
		{"negative", []routeBBox{box(-0.5, -0.5, -0.5, 0)}, 2, ""},
		{"pole", []routeBBox{box(89, 0, 90, 1)}, 0, "area_not_checkable"},
		{"date line", []routeBBox{box(0, 179, 1, 180)}, 0, "area_not_checkable"},
	} {
		cells, block := routeCells(tc.frames)
		reason := ""
		if block != nil {
			reason = block.reason
		}
		if len(cells) != tc.cells || reason != tc.reason {
			t.Errorf("%s: %d cells, block %q, want %d, %q", tc.name, len(cells), reason, tc.cells, tc.reason)
		}
	}
	if got := (routeCell{lat: 5, lng: 5}).segment(); got != "E5_N5" {
		t.Errorf("segment of 5,5 = %s", got)
	}
	if got := (routeCell{lat: -1, lng: -1}).segment(); got != "W5_S5" {
		t.Errorf("segment of -1,-1 = %s", got)
	}
}

func TestPointsFrameLeavesTheGridAtPolesAndDateLine(t *testing.T) {
	for _, tc := range []struct {
		name   string
		points []routeResolverRef
		reason string
	}{
		{"zero coordinate", []routeResolverRef{coordinatePoint(0, 0)}, ""},
		{"pole", []routeResolverRef{coordinatePoint(90, 0)}, "area_not_checkable"},
		{"just below the pole", []routeResolverRef{coordinatePoint(89.99, 0)}, "area_not_checkable"},
		{"east edge", []routeResolverRef{coordinatePoint(0, 180)}, "area_not_checkable"},
		{"west edge", []routeResolverRef{coordinatePoint(0, -180)}, "area_not_checkable"},
		{"across the date line", []routeResolverRef{coordinatePoint(0, 179.5), coordinatePoint(0, -179.5)}, "area_not_checkable"},
		{"next to the date line", []routeResolverRef{coordinatePoint(0, 179.5), coordinatePoint(0, 179.6)}, ""},
	} {
		_, block := routeCells([]routeBBox{pointsFrame(tc.points...)})
		reason := ""
		if block != nil {
			reason = block.reason
		}
		if reason != tc.reason {
			t.Errorf("%s: block = %q, want %q", tc.name, reason, tc.reason)
		}
	}
}

// Both direct tools give the same answer to the same obstacle and do not ask
// the routing service.
func TestDirectToolsShareTheirChecks(t *testing.T) {
	called := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","status":"blocked","features":[{"properties":{"track-length":"1200","filtered ascend":"34"}}]}`))
	}))
	defer server.Close()
	for _, tc := range []struct {
		name           string
		log            routeFileLog
		toLat, toLng   float64
		profile, param string
		want           map[string]any
		segmentReads   int
	}{
		{name: "missing segment", log: routeFileLog{absent: named("E10_N45")}, toLat: 48.1, toLng: 11.1, segmentReads: 1,
			want: map[string]any{"reason": "missing_segments", "next_step": "ask_admin_for_routing_data", "missing": map[string]any{"count": 1, "examples": []string{"E10_N45"}}}},
		{name: "empty segment", log: routeFileLog{empty: named("E10_N45")}, toLat: 48.1, toLng: 11.1, segmentReads: 1,
			want: map[string]any{"reason": "missing_segments", "missing": map[string]any{"count": 1, "examples": []string{"E10_N45"}}}},
		{name: "version conflict", log: routeFileLog{wrong: named("E10_N45")}, toLat: 48.1, toLng: 11.1, segmentReads: 1,
			want: map[string]any{"reason": "incompatible_segments", "next_step": "ask_admin_to_renew_routing_data", "incompatible": map[string]any{"count": 1, "examples": []string{"E10_N45"}}}},
		{name: "unreadable segment", log: routeFileLog{broken: named("E10_N45")}, toLat: 48.1, toLng: 11.1, segmentReads: 1,
			want: map[string]any{"reason": "unreadable_segments", "next_step": "ask_admin_to_check_routing_data", "unreadable": map[string]any{"count": 1, "examples": []string{"E10_N45"}}}},
		{name: "unreadable header", log: routeFileLog{cut: named("E10_N45")}, toLat: 48.1, toLng: 11.1, segmentReads: 1,
			want: map[string]any{"reason": "unreadable_segments", "unreadable": map[string]any{"count": 1, "examples": []string{"E10_N45"}}}},
		{name: "long leg comes first", log: routeFileLog{absent: named("E")}, toLat: 50, toLng: 13, profile: "no-such-profile",
			want: map[string]any{"reason": "leg_too_long", "next_step": "ask_for_waypoints"}},
		{name: "unknown profile", toLat: 48.1, toLng: 11.1, profile: "no-such-profile",
			want: map[string]any{"reason": "unknown_profile", "next_step": "choose_from_list_routing_profiles"}},
		{name: "unknown parameter", toLat: 48.1, toLng: 11.1, param: `,"profile_params":{"no_such_param":1}`,
			want: map[string]any{"reason": "invalid_profile_params", "next_step": "use_params_from_list_routing_profiles"}},
		{name: "nested parameter", toLat: 48.1, toLng: 11.1, param: `,"profile_params":{"SAC_scale_limit":{"a":1}}`,
			want: map[string]any{"reason": "invalid_profile_params", "next_step": "use_params_from_list_routing_profiles"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := defaultString(tc.profile, "hiking-mountain")
			calls := map[string]string{
				"plan_route":         fmt.Sprintf(`{"waypoints":[[11,48],[%v,%v]],"profile":%q%s}`, tc.toLng, tc.toLat, profile, tc.param),
				"plan_route_between": fmt.Sprintf(`{"from":{"lat":48,"lng":11},"to":{"lat":%v,"lng":%v},"profile_key":%q%s}`, tc.toLat, tc.toLng, profile, tc.param),
			}
			var results []any
			for name, args := range calls {
				log := tc.log
				deps := log.deps(t)
				deps.BRouterURL = server.URL
				run := executePlanRoute
				if name == "plan_route_between" {
					run = executePlanRouteBetween
				}
				got, err := run(t.Context(), deps, "user", json.RawMessage(args))
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				m := got.(map[string]any)
				if m["status"] != routeStatusBlocked {
					t.Fatalf("%s: %v, want a block", name, m)
				}
				for key, want := range tc.want {
					if !reflect.DeepEqual(m[key], want) {
						t.Errorf("%s: %s = %v, want %v", name, key, m[key], want)
					}
				}
				if len(log.reads) != tc.segmentReads {
					t.Errorf("%s: read %v, want %d files", name, log.reads, tc.segmentReads)
				}
				tool := &Tool{Name: name}
				if out := completedRead(tool, got); out.Outcome != agent.OutcomeBlocked || strings.Contains(out.Summary, "private") {
					t.Errorf("%s: outcome %q, %s", name, out.Outcome, out.Summary)
				}
				results = append(results, got)
			}
			if !reflect.DeepEqual(results[0], results[1]) {
				t.Errorf("the tools differ: %v and %v", results[0], results[1])
			}
		})
	}
	if called != 0 {
		t.Fatalf("the routing service was asked %d times", called)
	}

	// Without a readable version basis the attempt is allowed and marked.
	for _, noLookup := range []bool{false, true} {
		log := routeFileLog{noLookup: noLookup}
		deps := log.deps(t)
		deps.BRouterURL = server.URL
		got, err := executePlanRoute(t.Context(), deps, "user", json.RawMessage(`{"waypoints":[[0,0],[0.1,0.1]],"profile":"hiking-mountain"}`))
		if err != nil {
			t.Fatal(err)
		}
		want := versionCheckOK
		if noLookup {
			want = versionCheckOpen
		}
		m := got.(map[string]any)
		if m["segment_version_check"] != want || m["preview"] != true || m["distance_m"] != 1200.0 || m["ascent_m"] != 34.0 || m["status"] != nil {
			t.Errorf("no lookup %t: %v", noLookup, m)
		}
	}
	if called != 2 {
		t.Fatalf("the routing service was asked %d times, want 2", called)
	}
}

func TestDirectLegLimitAllowsEquality(t *testing.T) {
	from, to := coordinatePoint(0, 0), coordinatePoint(0, 0.5)
	d := legDistance(from, to)
	if waypointsForLeg(d, d) != 0 || waypointsForLeg(d, d-1) != 1 {
		t.Fatalf("legs of %v m need %d and %d waypoints", d, waypointsForLeg(d, d), waypointsForLeg(d, d-1))
	}
	t.Setenv("SKADIA_AGENT_MAX_DIRECT_LEG_M", "55000")
	if block := longLegBlock([]routeResolverRef{from, to}); block == nil || block.details["suggested_waypoint_count"] != 1 {
		t.Fatalf("block = %+v", block)
	}
	t.Setenv("SKADIA_AGENT_MAX_DIRECT_LEG_M", "56000")
	if block := longLegBlock([]routeResolverRef{from, to}); block != nil {
		t.Fatalf("block = %+v", block)
	}
}

// A point that cannot be used stops the whole call before any file is read:
// neither a middle point nor an end point is skipped.
func TestUnusablePointStopsTheCall(t *testing.T) {
	expired := routeRefPrefix + "00000000-0000-4000-8000-000000000000"
	bad := map[string]string{
		"expired":        `{"ref":"` + expired + `"}`,
		"malformed":      `{"ref":"synthetic-secret-value"}`,
		"half":           `{"lat":48.05}`,
		"empty":          `{}`,
		"blank ref":      `{"ref":"  "}`,
		"ref and number": `{"ref":"` + expired + `","lat":48}`,
		"out of range":   `{"lat":91,"lng":0}`,
	}
	for name, point := range bad {
		for tool, call := range map[string]struct {
			run  func(context.Context, *Deps, string, json.RawMessage) (any, error)
			args string
		}{
			"analyze":  {executeAnalyzeRoutePoints, `{"points":[{"lat":48,"lng":11},` + point + `,{"lat":48.1,"lng":11.1}],"intent":"direct_route"}`},
			"coverage": {executeGetRoutingCoverage, `{"points":[{"lat":48,"lng":11},` + point + `]}`},
			"status":   {executeGetAgentServiceStatus, `{"services":["weather"],"points":[` + point + `]}`},
			"between":  {executePlanRouteBetween, `{"from":{"lat":48,"lng":11},"via":[` + point + `],"to":{"lat":48.1,"lng":11.1},"profile_key":"hiking-mountain"}`},
			"suggest":  {executeSuggestRouteGoal, `{"start":` + point + `,"profile_key":"x"}`},
			"near":     {executeResolveRoutePlace, `{"query":"Synthetic","near":` + point + `}`},
			"feature":  {executeResolveRouteFeature, `{"query":"Synthetic","near":` + point + `}`},
			"own":      {executeResolveUserLocation, `{"near":` + point + `}`},
			"geocode":  {executeGeocodePlace, `{"query":"Synthetic","near":` + point + `}`},
		} {
			log := routeFileLog{}
			deps, _ := withReferences(log.deps(t), "user")
			_, err := call.run(t.Context(), deps, "user", json.RawMessage(call.args))
			if text := inputError(t, err); strings.Contains(text, "secret") || strings.Contains(text, "0000") {
				t.Errorf("%s, %s: the message repeats the value: %s", tool, name, text)
			}
			if len(log.reads) != 0 {
				t.Errorf("%s, %s: read %v", tool, name, log.reads)
			}
		}
	}
}

func TestRoutePointCountIncludesEveryPoint(t *testing.T) {
	line := func(n int) string {
		coords := make([][2]float64, n)
		for i := range coords {
			coords[i] = [2]float64{48 + float64(i)/1000, 11}
		}
		return pointsJSON(t, coords...)
	}
	waypoints := func(n int) string {
		return "[" + strings.TrimSuffix(strings.Repeat("[11,48],", n), ",") + "]"
	}
	for _, tc := range []struct {
		name string
		run  func(context.Context, *Deps, string, json.RawMessage) (any, error)
		args func(points int) string
	}{
		{"analyze", executeAnalyzeRoutePoints, func(n int) string { return `{"intent":"direct_route","points":` + line(n) + `}` }},
		{"coverage", executeGetRoutingCoverage, func(n int) string { return `{"points":` + line(n) + `}` }},
		{"status", executeGetAgentServiceStatus, func(n int) string { return `{"services":["coverage"],"points":` + line(n) + `}` }},
		{"between", executePlanRouteBetween, func(n int) string {
			return `{"from":{"lat":48,"lng":11},"to":{"lat":48,"lng":11},"profile_key":"no-such-profile","via":` + line(n-2) + `}`
		}},
		{"plan", executePlanRoute, func(n int) string { return `{"profile":"no-such-profile","waypoints":` + waypoints(n) + `}` }},
	} {
		log := routeFileLog{}
		if _, err := tc.run(t.Context(), log.deps(t), "user", json.RawMessage(tc.args(25))); err != nil {
			t.Errorf("%s: 25 points: %v", tc.name, err)
		}
		log = routeFileLog{}
		_, err := tc.run(t.Context(), log.deps(t), "user", json.RawMessage(tc.args(26)))
		if text := inputError(t, err); !strings.Contains(text, "25") || len(log.reads) != 0 {
			t.Errorf("%s: 26 points: %q, read %d files", tc.name, text, len(log.reads))
		}
	}
	// References and points count together.
	deps, places := withReferences((&routeFileLog{}).deps(t), "user", coordinatePoint(48, 11))
	ref := `"` + places[0] + `"`
	refs := "[" + strings.TrimSuffix(strings.Repeat(ref+",", 20), ",") + "]"
	_, err := executeGetRoutingCoverage(t.Context(), deps, "user", json.RawMessage(`{"place_refs":`+refs+`,"points":`+line(6)+`}`))
	inputError(t, err)
}

// Every file is asked for once, however often the legs repeat a cell, and
// nothing is read beyond the limit or after the call was cancelled.
func TestRoutingDiagnosisReadsEachFileOnce(t *testing.T) {
	log := routeFileLog{}
	there := `{"lat":48.5,"lng":11.5},{"lat":48.6,"lng":11.6}`
	args := json.RawMessage(`{"intent":"direct_route","points":[` + there + `,` + there + `,` + there + `]}`)
	if _, err := executeAnalyzeRoutePoints(t.Context(), log.deps(t), "user", args); err != nil {
		t.Fatal(err)
	}
	if len(log.reads) != 1 || !isSegment(log.reads[0]) {
		t.Fatalf("direct route over one cell read %v", log.reads)
	}

	log = routeFileLog{}
	if _, err := executeAnalyzeRoutePoints(t.Context(), log.deps(t), "user", json.RawMessage(`{"points":[`+there+`]}`)); err != nil || len(log.reads) != 0 {
		t.Fatalf("measuring distances read %v, %v", log.reads, err)
	}

	coverage := func(ctx context.Context, log *routeFileLog, maxLng float64) (map[string]any, error) {
		got, err := executeGetRoutingCoverage(ctx, log.deps(t), "user", json.RawMessage(fmt.Sprintf(`{"bbox":{"min_lat":40,"min_lng":0,"max_lat":40.5,"max_lng":%v}}`, maxLng)))
		m, _ := got.(map[string]any)
		return m, err
	}
	log = routeFileLog{}
	got, err := coverage(t.Context(), &log, 63)
	if err != nil || got["cells"] != 64 {
		t.Fatalf("64 cells: %v, %v", got, err)
	}
	seen := map[string]int{}
	for _, path := range log.reads {
		if seen[path]++; seen[path] > 1 {
			t.Fatalf("%s was read twice", path)
		}
	}
	// 13 segments, 64 graph tiles, 64 elevation cells in their first
	// directory and seven layers of 64 cells.
	if want := 13 + 64 + 64 + 7*64; len(log.reads) != want {
		t.Fatalf("64 cells read %d files, want %d", len(log.reads), want)
	}

	log = routeFileLog{}
	if got, err = coverage(t.Context(), &log, 64); err != nil || got["reason"] != "area_too_large" || got["next_step"] != "narrow_the_area" || len(log.reads) != 0 {
		t.Fatalf("65 cells: %v, %v, read %d files", got, err, len(log.reads))
	}

	ctx, cancel := context.WithCancel(t.Context())
	log = routeFileLog{}
	log.onRead = func() {
		if len(log.reads) == 5 {
			cancel()
		}
	}
	if _, err = coverage(ctx, &log, 63); !errors.Is(err, context.Canceled) || len(log.reads) != 5 {
		t.Fatalf("cancelled during the fifth read: %v after %d reads", err, len(log.reads))
	}
}

func TestRoutingCoverageSaysWhatBlocksEachKindOfPlanning(t *testing.T) {
	suggester := func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		return RouteGoalSuggestionResponse{}, nil
	}
	kept, streets := withReferences(&Deps{}, "user", routeResolverRef{Kind: "street", Source: "osm_ways", GeometryKind: geosearch.GeometryLine, Name: "Synthetic Lane", Lat: 48.5, Lng: 11.5})
	const point = `"points":[{"lat":48.5,"lng":11.5}]`
	for _, tc := range []struct {
		name         string
		log          routeFileLog
		noSuggester  bool
		args         string
		direct, goal string
	}{
		{name: "all present", args: point, direct: "data_present", goal: "data_present"},
		{name: "graph missing", log: routeFileLog{absent: named("tile_48")}, args: point, direct: "data_present", goal: "missing_route_graph"},
		{name: "segment missing", log: routeFileLog{absent: named("E10")}, args: point, direct: "missing_segments", goal: "data_present"},
		{name: "no suggestion search", noSuggester: true, args: point, direct: "data_present", goal: "suggestion_unavailable"},
		{name: "unknown profile", args: point + `,"profile_key":"no-such-profile"`, direct: "unknown_profile", goal: "unknown_profile"},
		{name: "direct profile", args: point + `,"profile_key":"hiking-mountain"`, direct: "data_present", goal: "not_applicable"},
		{name: "point on a street", args: `"place_refs":["` + streets[0] + `"]`, direct: "orientation_point", goal: "orientation_point"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := tc.log.deps(t)
			deps.services = kept.services
			if !tc.noSuggester {
				deps.RouteGoalSuggester = suggester
			}
			out, err := executeGetRoutingCoverage(reading(t.Context()), deps, "user", json.RawMessage(`{`+tc.args+`}`))
			if err != nil {
				t.Fatal(err)
			}
			got := out.(map[string]any)
			for key, want := range map[string]string{"direct_planning": tc.direct, "goal_planning": tc.goal} {
				plan := got[key].(map[string]any)
				if want == "not_applicable" {
					if plan["status"] != want || plan["reason"] != "profile_not_for_round_trip" {
						t.Errorf("%s = %v, want no block", key, plan)
					}
				} else if want == "data_present" {
					if plan["status"] != want || plan["route_guaranteed"] != false {
						t.Errorf("%s = %v, want data without a promise", key, plan)
					}
				} else if plan["status"] != routeStatusBlocked || plan["reason"] != want || plan["next_step"] == "" {
					t.Errorf("%s = %v, want %s", key, plan, want)
				}
			}
			raw, err := json.Marshal(got)
			if err != nil || strings.Contains(string(raw), "/") {
				t.Errorf("the result names a path: %s, %v", raw, err)
			}
		})
	}
}

// The whole area of several points says nothing about the legs between them.
func TestRoutingCoverageSaysWhenLegsAreNotChecked(t *testing.T) {
	const far = `{"points":[{"lat":48.5,"lng":10},{"lat":48.5,"lng":13}]`
	for args, want := range map[string]any{
		far + `}`:                            "not_checked",
		far + `,"intent":"direct"}`:          "leg_too_long",
		`{"points":[{"lat":48.5,"lng":11}]}`: nil,
	} {
		out, err := executeGetRoutingCoverage(reading(t.Context()), (&routeFileLog{}).deps(t), "user", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		got := out.(map[string]any)
		if want == "leg_too_long" {
			if got["reason"] != want {
				t.Errorf("%s: %v", args, got)
			}
			continue
		}
		if plan := got["direct_planning"].(map[string]any); plan["leg_lengths"] != want {
			t.Errorf("%s: %v, want the legs %v", args, plan, want)
		}
	}
}

func TestServiceStatusNamesTheBlockedKindOfPlanning(t *testing.T) {
	log := routeFileLog{absent: named("E10")}
	deps := log.deps(t)
	deps.RouteGoalSuggester = func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
		return RouteGoalSuggestionResponse{}, nil
	}
	for args, want := range map[string][2]string{
		`"points":[{"lat":48.5,"lng":11.5}]`:                                 {"missing_segments", "blocked: direct_planning"},
		`"points":[{"lat":48.5,"lng":11.5}],"profile_key":"hiking-mountain"`: {"missing_segments", "blocked: direct_planning"},
		`"bbox":{"min_lat":40,"min_lng":0,"max_lat":48,"max_lng":8}`:         {"area_too_large", "blocked: any route here"},
	} {
		out, err := executeGetAgentServiceStatus(reading(t.Context()), deps, "user", json.RawMessage(`{"services":["coverage"],`+args+`}`))
		if err != nil {
			t.Fatal(err)
		}
		got := out.(map[string]any)
		if reasons := got["blocking_reasons"].([]string); len(reasons) != 1 || reasons[0] != want[0] || !strings.HasSuffix(got["recommended_next_step"].(string), want[1]) {
			t.Errorf("%s: %v, %v", args, reasons, got["recommended_next_step"])
		}
	}
}

func TestRoutingCoverageLimitsExamples(t *testing.T) {
	log := routeFileLog{absent: named("tile_", "4", "N4")}
	out, err := executeGetRoutingCoverage(t.Context(), log.deps(t), "user", json.RawMessage(`{"bbox":{"min_lat":40,"min_lng":0,"max_lat":41,"max_lng":4}}`))
	if err != nil {
		t.Fatal(err)
	}
	got := out.(map[string]any)
	for _, key := range []string{"route_graph", "elevation", "coverage_layers"} {
		missing, _ := got[key].(map[string]any)["missing"].(map[string]any)
		if examples, _ := missing["examples"].([]string); missing["count"] != 10 || len(examples) != 3 || missing["more"] != true {
			t.Errorf("%s = %v, want 10 missing cells with three examples", key, got[key])
		}
	}
	if gaps := got["coverage_layers"].(map[string]any)["layers_with_gaps"].([]string); len(gaps) != 7 {
		t.Errorf("layers with gaps = %v", gaps)
	}
}

func TestRoutingCoverageGeometryIsExclusive(t *testing.T) {
	box := `"bbox":{"min_lat":48,"min_lng":11,"max_lat":48.1,"max_lng":11.1}`
	for _, args := range []string{
		`{` + box + `,"points":[{"lat":48,"lng":11}]}`,
		`{` + box + `,"place_refs":["route-ref:x"]}`,
		`{"bbox":{"min_lat":49,"min_lng":11,"max_lat":48,"max_lng":12}}`,
		`{"bbox":{"min_lat":48,"min_lng":179,"max_lat":49,"max_lng":-179}}`,
	} {
		log := routeFileLog{}
		_, err := executeGetRoutingCoverage(t.Context(), log.deps(t), "user", json.RawMessage(args))
		inputError(t, err)
		if len(log.reads) != 0 {
			t.Errorf("%s read %v", args, log.reads)
		}
	}
	log := routeFileLog{}
	got, err := executeGetRoutingCoverage(t.Context(), log.deps(t), "user", json.RawMessage(`{}`))
	if m := got.(map[string]any); err != nil || m["reason"] != "no_points_or_bbox" || m["direct_planning"] != nil || len(log.reads) != 0 {
		t.Errorf("without geometry: %v, %v", got, err)
	}
}

// A point on a street, a trail or an area shows where it lies. Only the
// reference carries that, so only references are refused.
func TestPlanningRefusesOrientationPoints(t *testing.T) {
	kept, _ := withReferences(&Deps{}, "user")
	ref := func(geometry string) string {
		return placeRefs(kept, routeResolverRef{Kind: "x", Source: "osm_pois", GeometryKind: geometry, Name: "Synthetic", Lat: 48.5, Lng: 11.5})[0]
	}
	for geometry, want := range map[string]string{
		geosearch.GeometryLine: "orientation_point", geosearch.GeometryPolygon: "orientation_point", "": "unclear_place",
	} {
		for position, args := range map[int]string{
			1: `{"from":{"ref":"` + ref(geometry) + `"},"to":{"lat":48.6,"lng":11.6},"profile_key":"hiking-mountain"}`,
			2: `{"from":{"lat":48.6,"lng":11.6},"via":[{"ref":"` + ref(geometry) + `"}],"to":{"lat":48.6,"lng":11.6},"profile_key":"hiking-mountain"}`,
		} {
			log := routeFileLog{}
			deps := log.deps(t)
			deps.services = kept.services
			got, err := executePlanRouteBetween(t.Context(), deps, "user", json.RawMessage(args))
			if m := got.(map[string]any); err != nil || m["reason"] != want || m["point"] != position || len(log.reads) != 0 {
				t.Errorf("%q at %d: %v, %v", geometry, position, got, err)
			}
		}
		if got, err := executeSuggestRouteGoal(t.Context(), &Deps{services: kept.services, RouteGoalSuggester: func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
			t.Error("the suggestion search was asked")
			return RouteGoalSuggestionResponse{}, nil
		}}, "user", json.RawMessage(`{"start":{"ref":"`+ref(geometry)+`"},"profile_key":"mtb"}`)); err != nil || got.(map[string]any)["reason"] != want {
			t.Errorf("suggestion from %q: %v, %v", geometry, got, err)
		}
	}
}

func TestQueryCoverageReportsReadCodesOnly(t *testing.T) {
	var asked []string
	run := func(values map[string]int, loaded bool, layers string) (map[string]any, error) {
		asked = nil
		deps := &Deps{CoverageAtPoint: func(_ context.Context, layers []string, _, _ float64) (map[string]int, bool) {
			asked = layers
			return values, loaded
		}}
		got, err := executeQueryCoverage(t.Context(), deps, "", json.RawMessage(`{"lat":0,"lon":0,"layers":"`+layers+`"}`))
		m, _ := got.(map[string]any)
		return m, err
	}
	got, err := run(map[string]int{"forest": 0, "noise": 7}, true, "forest, noise,forest")
	if err != nil || got["status"] != "ok" || !reflect.DeepEqual(got["raw_codes"], map[string]any{"forest": 0, "noise": 7}) || !reflect.DeepEqual(asked, []string{"forest", "noise"}) {
		t.Fatalf("all read: %v, %v, asked %v", got, err, asked)
	}
	got, err = run(map[string]int{"forest": 3, "noise": -1}, true, "forest,noise,traffic")
	if err != nil || got["status"] != "partial" || !reflect.DeepEqual(got["raw_codes"], map[string]any{"forest": 3}) || !reflect.DeepEqual(got["unknown_layers"], []string{"noise", "traffic"}) {
		t.Fatalf("partly read: %v, %v", got, err)
	}
	for _, loaded := range []bool{true, false} {
		got, err = run(map[string]int{"forest": -1}, loaded, "forest")
		if err != nil || got["status"] != "unavailable" || got["raw_codes"] != nil {
			t.Fatalf("nothing read, loaded %t: %v, %v", loaded, got, err)
		}
		if out := completedRead(&Tool{Name: "query_coverage"}, got); out.Outcome != agent.OutcomeBlocked {
			t.Fatalf("nothing read: outcome %q", out.Outcome)
		}
	}
	for _, layers := range []string{"", "../secret", "forest,landuse,water,protected,urbanization,river_proximity,noise,traffic,populate"} {
		_, err := run(nil, true, layers)
		if text := inputError(t, err); strings.Contains(text, "secret") || asked != nil {
			t.Errorf("%q: %s, asked %v", layers, text, asked)
		}
	}
}

func TestRetiredRouteInputsAreNamed(t *testing.T) {
	for _, tc := range []struct{ tool, args, want string }{
		{"geocode_place", `{"query":"Synthetic","bbox":{"min_lat":48,"min_lng":11,"max_lat":49,"max_lng":12}}`, "bbox"},
		{"plan_route_between", `{"from":{"lat":48,"lng":11},"to":{"lat":48,"lng":11},"profile_key":"x","constraints":{"synthetic-secret":1}}`, "constraints"},
		{"resolve_route_feature", `{"query":"Synthetic","relation":"avoid"}`, "relation"},
		{"resolve_route_feature", `{"query":"Synthetic","feature_kind":"lake"}`, "lake"},
		{"analyze_route_points", `{"points":[{"lat":48,"lng":11}]}`, "points must contain at least 2 entries"},
		{"plan_route_between", `{"from":{"lat":"synthetic-secret","lng":11},"to":{"lat":48,"lng":11},"profile_key":"x"}`, "from.lat must be number"},
	} {
		var tool *Tool
		for _, candidate := range RouteTools() {
			if candidate.Name == tc.tool {
				tool = candidate
			}
		}
		text := inputError(t, ValidateToolArgs(tool, json.RawMessage(tc.args)))
		if !strings.Contains(text, tc.want) || strings.Contains(text, "secret") {
			t.Errorf("%s: %q, want %q", tc.tool, text, tc.want)
		}
	}
}
