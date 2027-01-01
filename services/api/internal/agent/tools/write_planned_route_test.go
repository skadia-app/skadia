package tools

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestSavePlannedRouteArguments(t *testing.T) {
	const token = `"preview_token":"00000000-0000-4000-8000-0000000000aa"`
	for name, tc := range map[string]struct{ args, want, refusal string }{
		"spelling": {`{` + token + `,"name":"  Synthetic Round ","description":" ","sport_type":" Hiking "}`,
			`{` + token + `,"name":"Synthetic Round","sport_type":"hiking","is_electric":false,"is_indoor":false,"is_virtual":false,"is_commute":false}`, ""},
		"modifier": {`{` + token + `,"name":"A","sport_type":"cycling","is_electric":true,"is_commute":true}`,
			`{` + token + `,"name":"A","sport_type":"cycling","is_electric":true,"is_indoor":false,"is_virtual":false,"is_commute":true}`, ""},
		"blank name":       {`{` + token + `,"name":"  ","sport_type":"hiking"}`, "", "must not be empty"},
		"no route sport":   {`{` + token + `,"name":"A","sport_type":"synthetic-secret"}`, "", "no sport a route can have"},
		"open sport":       {`{` + token + `,"name":"A","sport_type":"unknown"}`, "", "no sport a route can have"},
		"contradiction":    {`{` + token + `,"name":"A","sport_type":"e_mountain_biking","is_electric":false}`, "", "is_electric contradicts the sport"},
		"wrong value type": {`{` + token + `,"name":1}`, "", "wrong type"},
	} {
		got, err := savePlannedRouteRequest(json.RawMessage(tc.args))
		if tc.refusal != "" {
			if refused, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(refused.Error(), tc.refusal) || strings.Contains(refused.Error(), "secret") {
				t.Errorf("%s: %s, %v; want %q", name, got, err, tc.refusal)
			}
			continue
		}
		if err != nil || !jsonEqualRaw(got, json.RawMessage(tc.want)) {
			t.Errorf("%s: %s, %v", name, got, err)
		}
		if again, err := savePlannedRouteRequest(got); err != nil || !jsonEqualRaw(again, got) {
			t.Errorf("%s: a second pass changes it to %s, %v", name, again, err)
		}
	}
}

// Nothing about the route itself can be sent, also not by a caller that still
// knows the earlier arguments.
func TestSavePlannedRouteTakesNoRouteData(t *testing.T) {
	tool := SavePlannedRouteTool()
	const args = `{"preview_token":"00000000-0000-4000-8000-0000000000aa","name":"A","sport_type":"hiking"}`
	if err := validateArgs(tool.Name, tool.Input, tool.InputSchema, json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"profile", "geometry_geojson", "waypoints", "segments", "total_distance_m", "estimated_time_min", "difficulty", "enrichment", "route_label"} {
		if err := validateArgs(tool.Name, tool.Input, tool.InputSchema, json.RawMessage(strings.Replace(args, `{`, `{"`+field+`":"x",`, 1))); err == nil {
			t.Errorf("%s is accepted", field)
		}
	}
}

func TestSavePlannedRouteConfirmation(t *testing.T) {
	deps, _ := withReferences(&Deps{}, "user")
	points := positionsAt([2]float64{11, 48}, [2]float64{11, 48.001}, [2]float64{11, 48.003})
	points[0].Name, points[0].Source = "Synthetic\nDepot", "osm_pois"
	answer, err := calculate(t, deps, serviceLine(flatLine, shortSums), points)
	if err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"preview_token":"` + answer.PreviewToken + `","name":"Synthetic\nRound","description":"Slow","sport_type":"hiking"}`)
	prepared, err := prepareSavePlannedRoute(t.Context(), deps, "user", args)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(prepared.Preview)
	var got, want any
	_ = json.Unmarshal(raw, &got)
	_ = json.Unmarshal([]byte(`{"kind":"planned_route","name":"Synthetic Round","description":"Slow","sport_type":"hiking",
		"is_electric":false,"is_indoor":false,"is_virtual":false,"is_commute":false,"route_label":"`+answer.RouteLabel+`","profile":"Synthetic",
		"points":[{"name":"Synthetic Depot","lat":48,"lng":11},{"lat":48.001,"lng":11},{"lat":48.003,"lng":11}],
		"total_distance_m":340,"preview_expires_at":"2026-05-01T08:30:00Z"}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("confirmation = %s", raw)
	}
	for _, token := range []string{answer.RouteLabel, "00000000-0000-4000-8000-0000000000aa"} {
		if _, err := prepareSavePlannedRoute(t.Context(), deps, "user", json.RawMessage(`{"preview_token":"`+token+`","name":"A","sport_type":"hiking"}`)); err != agent.ErrRoutePreviewGone {
			t.Errorf("%s: %v", token, err)
		}
	}
}
