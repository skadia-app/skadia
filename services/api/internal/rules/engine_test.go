package rules_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestEvaluateGroups_AllGroupsMustMatch(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "distance_m", Op: "gte", Value: 10000.0},
		}},
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "sport_type", Op: "eq", Value: "running"},
		}},
	}
	act := map[string]any{"distance_m": 15000.0, "sport_type": "running"}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected match")
	}
	act2 := map[string]any{"distance_m": 5000.0, "sport_type": "running"}
	if rules.EvaluateGroups(groups, act2) {
		t.Error("expected no match when first group fails")
	}
}

func TestEvaluateGroups_OrWithinGroup(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "or", Conditions: []rules.Condition{
			{Field: "sport_type", Op: "eq", Value: "running"},
			{Field: "sport_type", Op: "eq", Value: "hiking"},
		}},
	}
	act := map[string]any{"sport_type": "hiking"}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected OR match")
	}
}

func TestEvaluateGroups_Geofence_Inside(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "inside", Value: map[string]any{
				"lat": 48.137, "lon": 11.576, "radius_m": 5000.0,
			}},
		}},
	}
	act := map[string]any{"start_lat": 48.1374, "start_lon": 11.5755}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected inside geofence")
	}
}

func TestEvaluateGroups_Geofence_CheckEnd(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "eq", Value: map[string]any{
				"check": "end", "mode": "inside", "shape": "circle",
				"lat": 48.137, "lon": 11.576, "radius_m": 5000.0,
			}},
		}},
	}
	act := map[string]any{"end_lat": 48.1374, "end_lon": 11.5755}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected end point inside geofence")
	}
	actNoEnd := map[string]any{"start_lat": 48.1374, "start_lon": 11.5755}
	if rules.EvaluateGroups(groups, actNoEnd) {
		t.Error("expected false when end coordinates missing")
	}
}

func TestEvaluateGroups_Geofence_CheckDefaultsToStart(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "eq", Value: map[string]any{
				"mode": "inside", "shape": "circle",
				"lat": 48.137, "lon": 11.576, "radius_m": 5000.0,
			}},
		}},
	}
	act := map[string]any{"start_lat": 48.1374, "start_lon": 11.5755}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected default check=start to match")
	}
}

func TestEvaluateGroups_Geofence_Outside(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "eq", Value: map[string]any{
				"check": "start", "mode": "outside", "shape": "circle",
				"lat": 48.137, "lon": 11.576, "radius_m": 100.0,
			}},
		}},
	}
	act := map[string]any{"start_lat": 49.0, "start_lon": 12.0}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected outside geofence to match")
	}
	actInside := map[string]any{"start_lat": 48.137, "start_lon": 11.576}
	if rules.EvaluateGroups(groups, actInside) {
		t.Error("expected outside geofence to NOT match when inside")
	}
}

func TestEvaluateGroups_Geofence_Polygon(t *testing.T) {
	polygon := `{"type":"Polygon","coordinates":[[[11.5,48.1],[11.6,48.1],[11.6,48.2],[11.5,48.2],[11.5,48.1]]]}`
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "eq", Value: map[string]any{
				"check": "start", "mode": "inside", "shape": "polygon",
				"polygon": polygon,
			}},
		}},
	}
	act := map[string]any{"start_lat": 48.15, "start_lon": 11.55}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected point inside polygon")
	}
	actOutside := map[string]any{"start_lat": 49.0, "start_lon": 12.0}
	if rules.EvaluateGroups(groups, actOutside) {
		t.Error("expected point outside polygon")
	}
}

func TestEvaluateGroups_Geofence_TrackPrecomputed(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "eq", Value: map[string]any{
				"check": "track", "mode": "inside", "shape": "circle",
				"lat": 48.137, "lon": 11.576, "radius_m": 1000.0,
			}},
		}},
	}
	key := rules.GeofenceTrackKey(map[string]any{
		"shape": "circle", "lat": 48.137, "lon": 11.576, "radius_m": 1000.0,
	})
	act := map[string]any{key: true}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected precomputed track result true")
	}
	actFalse := map[string]any{key: false}
	if rules.EvaluateGroups(groups, actFalse) {
		t.Error("expected precomputed track result false")
	}
	actMissing := map[string]any{}
	if rules.EvaluateGroups(groups, actMissing) {
		t.Error("expected false when track result missing")
	}
}

func TestEvaluateGroups_Pace(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "avg_pace_min_km", Op: "lte", Value: 5.0},
		}},
	}
	// avg_speed_ms = 3.5 m/s -> pace = 1000/(3.5*60) ~ 4.76 min/km
	act := map[string]any{"avg_speed_ms": 3.5}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected pace match")
	}
}

func TestEvalCondition_StartEndDistanceM(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "start_end_distance_m", Op: "lte", Value: 500.0},
		}},
	}
	act := map[string]any{"start_end_distance_m": 300.0}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected match at 300m")
	}
	act2 := map[string]any{"start_end_distance_m": 600.0}
	if rules.EvaluateGroups(groups, act2) {
		t.Error("expected no match at 600m")
	}
}

func TestEvalCondition_SunElevation(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "sun_elevation", Op: "lte", Value: -6.0},
		}},
	}
	act := map[string]any{"sun_elevation": -10.0}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected match at -10°")
	}
	act2 := map[string]any{"sun_elevation": -3.0}
	if rules.EvaluateGroups(groups, act2) {
		t.Error("expected no match at -3°")
	}
}

func TestApply_SetField(t *testing.T) {
	actions := []rules.Action{
		{Action: "set_field", Params: json.RawMessage(`{"field":"is_round_trip","value":true}`)},
	}
	changes := rules.Apply(actions)
	if len(changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(changes))
	}
	if changes[0].Field != "is_round_trip" {
		t.Errorf("expected field is_round_trip, got %s", changes[0].Field)
	}
	if changes[0].Value != true {
		t.Errorf("expected value true, got %v", changes[0].Value)
	}
}

func TestApply_SetField_Modifier(t *testing.T) {
	changes := rules.Apply([]rules.Action{
		{Action: "set_field", Params: json.RawMessage(`{"field":"is_electric","value":true}`)},
	})
	if len(changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(changes))
	}
	if changes[0].Field != "is_electric" || changes[0].Value != true {
		t.Fatalf("change = %#v, want is_electric=true", changes[0])
	}
}

func TestApply_SetField_UnknownFieldIgnored(t *testing.T) {
	actions := []rules.Action{
		{Action: "set_field", Params: json.RawMessage(`{"field":"user_id","value":"hack"}`)},
	}
	changes := rules.Apply(actions)
	if len(changes) != 0 {
		t.Errorf("expected 0 changes for unknown field, got %d", len(changes))
	}
}

func TestApply_SetElectric(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{"true", `{"electric":true}`, true},
		{"false", `{"electric":false}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changes := rules.Apply([]rules.Action{
				{Action: "set_electric", Params: json.RawMessage(tt.raw)},
			})
			if len(changes) != 1 {
				t.Fatalf("changes len = %d, want 1", len(changes))
			}
			if changes[0].Field != "is_electric" {
				t.Fatalf("field = %q, want is_electric", changes[0].Field)
			}
			if changes[0].Value != tt.want {
				t.Fatalf("value = %#v, want %v", changes[0].Value, tt.want)
			}
		})
	}
}

func TestApply_SetVirtualAndCommute(t *testing.T) {
	changes := rules.Apply([]rules.Action{
		{Action: "set_virtual", Params: json.RawMessage(`{"virtual":true}`)},
		{Action: "set_commute", Params: json.RawMessage(`{"commute":true}`)},
	})
	if len(changes) != 2 {
		t.Fatalf("changes len = %d, want 2", len(changes))
	}
	if changes[0].Field != "is_virtual" || changes[0].Value != true {
		t.Fatalf("first change = %#v, want is_virtual=true", changes[0])
	}
	if changes[1].Field != "is_commute" || changes[1].Value != true {
		t.Fatalf("second change = %#v, want is_commute=true", changes[1])
	}
}

func TestApply_SetSportTypeEmitsAtomicTuple(t *testing.T) {
	changes := rules.Apply([]rules.Action{
		{Action: "set_sport_type", Params: json.RawMessage(`{"sport_type":"cycling","sub_type":"mountain"}`)},
	})
	if len(changes) != 1 {
		t.Fatalf("changes len = %d, want 1", len(changes))
	}
	if changes[0].Field != "sport_tuple" {
		t.Fatalf("field = %q, want sport_tuple", changes[0].Field)
	}
	got, ok := changes[0].Value.(rules.SportTupleChange)
	if !ok {
		t.Fatalf("value type = %T, want rules.SportTupleChange", changes[0].Value)
	}
	if got.SportType != "cycling" || got.SubType != "mountain" {
		t.Fatalf("tuple = %#v, want cycling/mountain", got)
	}
}

func TestApply_SetSportTypeWithoutSubTypeClearsPreviousSubType(t *testing.T) {
	changes := rules.Apply([]rules.Action{
		{Action: "set_sport_type", Params: json.RawMessage(`{"sport_type":"running"}`)},
	})
	if len(changes) != 1 {
		t.Fatalf("changes len = %d, want 1", len(changes))
	}
	got, ok := changes[0].Value.(rules.SportTupleChange)
	if !ok {
		t.Fatalf("value type = %T, want rules.SportTupleChange", changes[0].Value)
	}
	if got.SportType != "running" || got.SubType != "" {
		t.Fatalf("tuple = %#v, want running with empty subtype", got)
	}
}

func TestEvalCondition_Between(t *testing.T) {
	activity := map[string]any{
		"distance_m": float64(25000),
	}
	// Value is "min,max" string
	c := rules.Condition{Field: "distance_m", Op: "between", Value: "21097,42195"}
	if !rules.EvaluateGroups([]rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{c}}}, activity) {
		t.Fatal("expected 25000 to be between 21097 and 42195")
	}
	// Outside range
	c2 := rules.Condition{Field: "distance_m", Op: "between", Value: "42195,100000"}
	if rules.EvaluateGroups([]rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{c2}}}, activity) {
		t.Fatal("expected 25000 to NOT be between 42195 and 100000")
	}
	// Edge: exactly at min boundary (inclusive)
	c3 := rules.Condition{Field: "distance_m", Op: "between", Value: "25000,30000"}
	if !rules.EvaluateGroups([]rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{c3}}}, activity) {
		t.Fatal("expected 25000 to be between 25000 and 30000 (inclusive)")
	}
}

func TestEvalCondition_EnrichmentFields(t *testing.T) {
	activity := map[string]any{
		"has_summit":               true,
		"summit_count":             2,
		"surface_gravel_pct":       float64(65.0),
		"has_structured_intervals": true,
	}
	makeGroups := func(c rules.Condition) []rules.ConditionGroup {
		return []rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{c}}}
	}
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_summit", Op: "eq", Value: true}), activity) {
		t.Fatal("has_summit should match")
	}
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "surface_gravel_pct", Op: "gte", Value: float64(50)}), activity) {
		t.Fatal("surface_gravel_pct >= 50 should match")
	}
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_structured_intervals", Op: "eq", Value: true}), activity) {
		t.Fatal("has_structured_intervals should match")
	}
	if rules.EvaluateGroups(makeGroups(rules.Condition{Field: "surface_gravel_pct", Op: "gte", Value: float64(80)}), activity) {
		t.Fatal("surface_gravel_pct >= 80 should not match (only 65)")
	}
}

// TestEvaluate_HasLift checks the boolean that GetActivityAsMap derives
// from a positive lift count.
func TestEvaluate_HasLift(t *testing.T) {
	makeGroups := func(c rules.Condition) []rules.ConditionGroup {
		return []rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{c}}}
	}
	with := map[string]any{"has_lift": true, "lift_count": 3}
	without := map[string]any{"has_lift": false, "lift_count": 0}

	// has_lift = true matches
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_lift", Op: "eq", Value: true}), with) {
		t.Error("has_lift=true should match has_lift eq true")
	}
	// has_lift = false does not match true-condition
	if rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_lift", Op: "eq", Value: true}), without) {
		t.Error("has_lift=false should NOT match has_lift eq true")
	}
	// lift_count gte 3 matches
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "lift_count", Op: "gte", Value: float64(3)}), with) {
		t.Error("lift_count=3 should match lift_count gte 3")
	}
	// lift_count gte 5 does not match (only 3)
	if rules.EvaluateGroups(makeGroups(rules.Condition{Field: "lift_count", Op: "gte", Value: float64(5)}), with) {
		t.Error("lift_count=3 should NOT match lift_count gte 5")
	}
}

func TestEvalCondition_HasTag_Neq(t *testing.T) {
	const (
		indoorID  = "00000000-0000-4000-8000-000000000001"
		frostID   = "00000000-0000-4000-8000-000000000002"
		outdoorID = "00000000-0000-4000-8000-000000000003"
	)
	activity := map[string]any{
		"tag_ids": []string{indoorID, frostID},
	}
	makeGroups := func(c rules.Condition) []rules.ConditionGroup {
		return []rules.ConditionGroup{{Logic: "and", Conditions: []rules.Condition{c}}}
	}
	// neq = tag is NOT present → true
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_tag", Op: "neq", Value: outdoorID}), activity) {
		t.Fatal("expected neq to return true when tag is absent")
	}
	// neq = tag IS present → false
	if rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_tag", Op: "neq", Value: indoorID}), activity) {
		t.Fatal("expected neq to return false when tag is present")
	}
	// Uppercase UUID operand matches case-insensitively in matchList.
	if rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_tag", Op: "neq", Value: strings.ToUpper(indoorID)}), activity) {
		t.Fatal("expected uppercase UUID neq to return false when tag is present")
	}
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_tag", Op: "eq", Value: strings.ToUpper(indoorID)}), activity) {
		t.Fatal("expected uppercase UUID operand to match lowercase tag_ids")
	}
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "tags", Op: "contains", Value: indoorID}), map[string]any{"tag_ids": []string{strings.ToUpper(indoorID)}}) {
		t.Fatal("expected lowercase UUID operand to match uppercase tag_ids value")
	}
	// An empty list is conclusive only if the tag_ids were loaded.
	if !rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_tag", Op: "neq", Value: outdoorID}), map[string]any{"tag_ids": []string{}}) {
		t.Fatal("expected neq to return true when activity has no tags")
	}
	if rules.EvaluateGroups(makeGroups(rules.Condition{Field: "has_tag", Op: "neq", Value: outdoorID}), map[string]any{}) {
		t.Fatal("missing tag_ids must not match neq")
	}
}

func TestEvaluateGroups_Geofence_DwellPrecomputed(t *testing.T) {
	groups := []rules.ConditionGroup{
		{Logic: "and", Conditions: []rules.Condition{
			{Field: "geofence", Op: "eq", Value: map[string]any{
				"check": "dwell", "mode": "inside", "shape": "circle",
				"lat": 48.137, "lon": 11.576, "radius_m": 200.0,
				"min_dwell_s": 1800.0,
			}},
		}},
	}
	key := rules.GeofenceDwellKey(map[string]any{
		"lat": 48.137, "lon": 11.576, "radius_m": 200.0, "min_dwell_s": 1800.0,
	})
	act := map[string]any{key: true}
	if !rules.EvaluateGroups(groups, act) {
		t.Error("expected dwell result true")
	}
	actFalse := map[string]any{key: false}
	if rules.EvaluateGroups(groups, actFalse) {
		t.Error("expected dwell result false")
	}
	// Missing key: should return false
	actMissing := map[string]any{}
	if rules.EvaluateGroups(groups, actMissing) {
		t.Error("expected false when dwell key not precomputed")
	}
}

func TestEvaluate_EmptyOrInvalidNumericValuesNeverMatch(t *testing.T) {
	activity := map[string]any{
		"distance_m":      float64(1000),
		"avg_speed_ms":    float64(3),
		"start_lat":       float64(48),
		"start_lon":       float64(11),
		"segment_efforts": []any{map[string]any{"segment_id": "e1698958-f1d8-47d4-9409-8e5360910b34", "rank": float64(2), "elapsed_time_s": float64(100)}},
		// Keys that missing/zero geometry would produce, set to "not inside".
		"_geofence_track_circle_0.000000_0.000000_0": false,
		"_geofence_dwell_0.000000_0.000000_0_0":      false,
	}
	tests := []struct {
		name string
		c    rules.Condition
	}{
		{"distance gt empty", rules.Condition{Field: "distance_m", Op: "gt", Value: ""}},
		{"distance lte empty", rules.Condition{Field: "distance_m", Op: "lte", Value: ""}},
		{"distance lt nil", rules.Condition{Field: "distance_m", Op: "lt", Value: nil}},
		{"distance gte NaN", rules.Condition{Field: "distance_m", Op: "gte", Value: "NaN"}},
		{"pace gte empty", rules.Condition{Field: "avg_pace_min_km", Op: "gte", Value: ""}},
		{"pace lte empty", rules.Condition{Field: "avg_pace_min_km", Op: "lte", Value: ""}},
		{"segment rank lte empty", rules.Condition{Field: "segment_effort_rank", Op: "lte", Value: map[string]any{"segment_id": "e1698958-f1d8-47d4-9409-8e5360910b34", "rank": ""}}},
		{"segment time lte missing", rules.Condition{Field: "segment_effort_time_s", Op: "lte", Value: map[string]any{"segment_id": "e1698958-f1d8-47d4-9409-8e5360910b34"}}},
		{"between NaN", rules.Condition{Field: "distance_m", Op: "between", Value: "NaN,5000"}},
		{"between Inf", rules.Condition{Field: "distance_m", Op: "between", Value: "0,Inf"}},
		{"between one side", rules.Condition{Field: "distance_m", Op: "between", Value: ",5000"}},
		{"between three", rules.Condition{Field: "distance_m", Op: "between", Value: "0,1,5000"}},
		{"geofence outside no coords", rules.Condition{Field: "geofence", Value: map[string]any{"mode": "outside", "shape": "circle"}}},
		{"geofence outside empty radius", rules.Condition{Field: "geofence", Value: map[string]any{"mode": "outside", "lat": 1.0, "lon": 1.0, "radius_m": ""}}},
		// Track/dwell checks with invalid geometry must not match even when
		// an entry exists under the key the invalid params would produce.
		{"track outside no coords", rules.Condition{Field: "geofence", Value: map[string]any{"check": "track", "mode": "outside", "shape": "circle"}}},
		{"track outside bad radius", rules.Condition{Field: "geofence", Value: map[string]any{"check": "track", "mode": "outside", "lat": 1.0, "lon": 1.0, "radius_m": "abc"}}},
		{"track outside empty polygon", rules.Condition{Field: "geofence", Value: map[string]any{"check": "track", "mode": "outside", "shape": "polygon"}}},
		{"dwell outside no coords", rules.Condition{Field: "geofence", Value: map[string]any{"check": "dwell", "mode": "outside"}}},
		{"dwell outside lat out of range", rules.Condition{Field: "geofence", Value: map[string]any{"check": "dwell", "mode": "outside", "lat": 95.0, "lon": 1.0, "radius_m": 10.0}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rules.Evaluate([]rules.Condition{tt.c}, activity) {
				t.Fatalf("condition %+v must not match", tt.c)
			}
		})
	}

	valid := []rules.Condition{
		{Field: "distance_m", Op: "gt", Value: "500"},
		{Field: "distance_m", Op: "between", Value: "500, 1500"},
		{Field: "segment_effort_rank", Op: "lte", Value: map[string]any{"segment_id": "e1698958-f1d8-47d4-9409-8e5360910b34", "rank": 3.0}},
	}
	for _, c := range valid {
		if !rules.Evaluate([]rules.Condition{c}, activity) {
			t.Errorf("valid condition %+v must match", c)
		}
	}
}

func TestApply_SetFieldStrictBool(t *testing.T) {
	tests := []struct {
		name   string
		params string
		want   int
	}{
		{"bool true", `{"field":"hide_map","value":true}`, 1},
		{"bool false", `{"field":"hide_map","value":false}`, 1},
		{"null", `{"field":"hide_map","value":null}`, 0},
		{"string", `{"field":"hide_map","value":"true"}`, 0},
		{"number", `{"field":"hide_map","value":1}`, 0},
		{"unknown field", `{"field":"user_id","value":true}`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changes := rules.Apply([]rules.Action{{Action: "set_field", Params: json.RawMessage(tt.params)}})
			if len(changes) != tt.want {
				t.Fatalf("changes = %v, want %d", changes, tt.want)
			}
			if tt.want == 1 {
				if _, ok := changes[0].Value.(bool); !ok {
					t.Fatalf("value type = %T", changes[0].Value)
				}
			}
		})
	}
}

func TestApply_WebhookEmitsURLString(t *testing.T) {
	changes := rules.Apply([]rules.Action{{Action: "webhook", Params: json.RawMessage(`{"url":"https://example.org/h","allowlist":["x"]}`)}})
	if len(changes) != 1 || changes[0].Field != "webhook" {
		t.Fatalf("changes = %v", changes)
	}
	if got, ok := changes[0].Value.(string); !ok || got != "https://example.org/h" {
		t.Fatalf("value = %#v", changes[0].Value)
	}
}

func TestApply_RunTaskEmitsScheduleID(t *testing.T) {
	id := "0a1b2c3d-0000-4000-8000-000000000009"
	changes := rules.Apply([]rules.Action{
		{Action: "run_task", Params: json.RawMessage(`{"schedule_id":"` + id + `"}`)},
		{Action: "run_task", Params: json.RawMessage(`{}`)},
	})
	if len(changes) != 1 || changes[0].Field != "run_task" {
		t.Fatalf("changes = %v", changes)
	}
	if got, ok := changes[0].Value.(string); !ok || got != id {
		t.Fatalf("value = %#v", changes[0].Value)
	}
}

func TestGeofenceTrackSpecMatchesEngineKeys(t *testing.T) {
	// String coordinates must parse to the same key the engine reads, so a
	// precomputed result injected under spec.Key is found during evaluation.
	track := map[string]any{"check": "track", "mode": "inside", "shape": "circle", "lat": "51.5", "lon": "10.25", "radius_m": "500"}
	spec, ok := rules.ParseGeofenceTrackSpec(track)
	if !ok {
		t.Fatal("track spec with string coordinates must parse")
	}
	if spec.Dwell || spec.Polygon != "" || spec.Lat != 51.5 || spec.Lon != 10.25 || spec.RadiusM != 500 {
		t.Fatalf("spec = %+v", spec)
	}
	if spec.Key != rules.GeofenceTrackKey(track) {
		t.Fatalf("key = %q, want %q", spec.Key, rules.GeofenceTrackKey(track))
	}
	c := rules.Condition{Field: "geofence", Value: track}
	if !rules.Evaluate([]rules.Condition{c}, map[string]any{spec.Key: true}) {
		t.Fatal("inside track check must match the injected result")
	}
	outside := map[string]any{"check": "track", "mode": "outside", "lat": "51.5", "lon": "10.25", "radius_m": "500"}
	if !rules.Evaluate([]rules.Condition{{Field: "geofence", Value: outside}}, map[string]any{spec.Key: false}) {
		t.Fatal("outside track check must match a false injected result")
	}

	dwell := map[string]any{"check": "dwell", "lat": 51.5, "lon": "10.25", "radius_m": 300, "min_dwell_s": "1800"}
	dspec, ok := rules.ParseGeofenceTrackSpec(dwell)
	if !ok || !dspec.Dwell || dspec.MinDwellS != 1800 || dspec.Key != rules.GeofenceDwellKey(dwell) {
		t.Fatalf("dwell spec = %+v ok=%v", dspec, ok)
	}

	polygon := map[string]any{"check": "track", "shape": "polygon", "polygon": `{"type":"Polygon","coordinates":[[[0,0],[1,1],[1,0],[0,0]]]}`}
	pspec, ok := rules.ParseGeofenceTrackSpec(polygon)
	if !ok || pspec.Polygon == "" || pspec.Key != rules.GeofenceTrackKey(polygon) {
		t.Fatalf("polygon spec = %+v ok=%v", pspec, ok)
	}

	for name, params := range map[string]map[string]any{
		"start check":      {"check": "start", "lat": 1.0, "lon": 1.0, "radius_m": 10.0},
		"missing lat":      {"check": "track", "lon": 1.0, "radius_m": 10.0},
		"zero radius":      {"check": "track", "lat": 1.0, "lon": 1.0, "radius_m": 0.0},
		"lon out of range": {"check": "dwell", "lat": 1.0, "lon": 181.0, "radius_m": 10.0},
		"bad min dwell":    {"check": "dwell", "lat": 1.0, "lon": 1.0, "radius_m": 10.0, "min_dwell_s": "x"},
		"empty polygon":    {"check": "track", "shape": "polygon", "polygon": ""},
	} {
		if _, ok := rules.ParseGeofenceTrackSpec(params); ok {
			t.Errorf("%s: ParseGeofenceTrackSpec must reject %v", name, params)
		}
	}
}

func TestDwellGeometryKeysAndDuration(t *testing.T) {
	zone := map[string]any{"check": "dwell", "shape": "polygon", "polygon": `{"type":"Polygon","coordinates":[[[0,0],[1,1],[1,0],[0,0]]]}`, "min_dwell_s": 0}
	first, ok := rules.ParseGeofenceTrackSpec(zone)
	if !ok || first.Polygon == "" || !first.Dwell {
		t.Fatal(first)
	}
	zone["polygon"] = `{ "coordinates": [[[0.0,0],[1,1],[1,0],[0,0]]], "type":"Polygon"}`
	if first.Key != rules.GeofenceDwellKey(zone) {
		t.Fatal("equivalent polygons do not share a key")
	}
	zone["min_dwell_s"] = 1
	if first.Key == rules.GeofenceDwellKey(zone) {
		t.Fatal("duration lost")
	}
	for _, seconds := range []any{nil, 0.5, -1, "1.7"} {
		zone["min_dwell_s"] = seconds
		if _, ok := rules.ParseGeofenceTrackSpec(zone); ok {
			t.Fatalf("accepted %v", seconds)
		}
	}
	delete(zone, "min_dwell_s")
	if _, ok := rules.ParseGeofenceTrackSpec(zone); ok {
		t.Fatal("missing duration accepted")
	}
}
