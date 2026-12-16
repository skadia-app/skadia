package rules

import (
	"encoding/json"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"slices"
	"strings"
	"testing"
)

// All fields offered by the original activity and gear editors, independent
// of the registry under test. Removed fields must be reviewed deliberately.
const originalFields = `
aerobic_decoupling aerobic_training_effect anaerobic_training_effect avg_cadence avg_depth_m
avg_flow avg_heart_rate avg_lev_motor_power_w avg_pace_min_km avg_power_w avg_speed_ms
avg_temperature_c border_crossing_count climb_category_max climb_count commute_detected description
detected_lap_count distance_m efficiency_factor elapsed_time_s elevation_gain_m elevation_loss_m
end_city end_cns_pct gear_id gear_total_activities gear_total_distance_m gear_total_elevation_gain_m
gear_total_elevation_loss_m gear_total_moving_time_s gear_total_time_s geofence has_gastronomy_stop
has_gps has_hc_climb has_lift has_pass has_segment_effort has_sensor_type has_structured_intervals
has_summit has_tag hide_map intensity intensity_factor interval_count is_commute is_electric
is_indoor is_multisport_child is_multisport_parent is_virtual jump_count lev_battery_consumption_pct
lift_ascent_m lift_count lift_descent_m lift_distance_m lift_duration_s max_cadence max_depth_m
max_elevation_m max_heart_rate max_pace_min_km max_power_w max_speed_ms max_temperature_c
min_elevation_m min_heart_rate min_pace_min_km min_power_w min_speed_ms min_temperature_c month
moving_time_s net_ascent_m net_descent_m net_distance_m normalized_power_w num_active_lengths
photo_count pool_length_m recording_device_id recording_device_manufacturer
recording_device_product_name season segment_effort_rank segment_effort_time_s sensor_device_ids
source sport_environment sport_equipment_family sport_movement_family sport_tuple sport_type
start_city start_country start_country_code start_end_distance_m start_state stop_count summit_count
sun_elevation surface_gravel_pct surface_paved_pct surface_trail_pct surface_unknown_pct swim_stroke
time_of_day title total_grit trimp tss variability_index visibility weather_condition
weather_humidity weather_temp_c weather_temp_max_c weather_temp_min_c weather_wind_gusts_ms
weather_wind_speed_ms weekday workout_feel workout_rpe
`

func TestCatalogCoversOriginalEditor(t *testing.T) {
	for key := range strings.FieldsSeq(originalFields) {
		if _, ok := fieldIndex[key]; !ok {
			t.Errorf("original editor field %q is missing", key)
		}
	}
}

// Sample both sides of each public operator using the editor's wire format.
// A missing dependency must also suppress every operator, even is_null.
func TestCatalogRoundTrips(t *testing.T) {
	for _, f := range Fields {
		for _, op := range f.Operators {
			t.Run(f.Field+"/"+op, func(t *testing.T) {
				value, match, miss := conditionExamples(f, op)
				raw, err := json.Marshal([]Condition{{Field: f.Field, Op: op, Value: value}})
				if err != nil {
					t.Fatal(err)
				}
				r := decisionRule(string(raw))
				r.TriggerEvent = f.Phase
				if r.TriggerEvent == gearTrigger {
					r.Actions = json.RawMessage(`[{"action":"notify","params":{"template":"Service"}}]`)
				}
				if err := NormalizeRule(&r, nil); err != nil {
					t.Fatal(err)
				}
				for _, tc := range []struct {
					input map[string]any
					want  string
				}{{match, "matched"}, {miss, "no_match"}, {map[string]any{}, "skipped"}} {
					if d := Decide(r, tc.input, true); d.Status != tc.want {
						t.Fatalf("%s with %v: got %+v, want %s", r.Conditions, tc.input, d, tc.want)
					}
				}
			})
		}
	}
}

func conditionExamples(f FieldDefinition, op string) (any, map[string]any, map[string]any) {
	key := f.Inputs[0]
	var operand, yes, no any = "sample", "sample", "other"
	if len(f.Options) > 0 {
		operand, yes, no = f.Options[0], f.Options[0], f.Options[1]
	}
	if f.Reference != "" {
		operand, yes, no = testTarget, testTarget, "eae70c00-0000-4000-8000-000000000022"
	}
	switch f.InputType {
	case "number":
		operand, yes, no = 5, 5, 8
		if f.Unit == "pace" {
			yes, no = 1000.0/300, 1000.0/480
		}
		switch op {
		case "gt":
			operand = 6
			yes, no = no, yes
		case "gte":
			operand = 8
			yes, no = no, yes
		case "lt":
			operand = 6
		case "between":
			operand = "5,7"
		}
	case "bool":
		operand, yes, no = true, true, false
	}
	switch f.Field {
	case "geofence":
		return map[string]any{"lat": 1, "lon": 1, "radius_m": 50}, map[string]any{"start_lat": 1, "start_lon": 1}, map[string]any{"start_lat": 2, "start_lon": 1}
	case "weather_condition":
		no = "Nebel"
	case "month", "weekday":
		yes, no = 1, 2
	case "season":
		yes, no = 4, 7
	case "has_lift":
		yes, no = 1, 0
	case "sport_type":
		operand, yes, no = "cycling", "cycling", "running"
	case "sport_tuple", "sport_environment", "sport_equipment_family", "sport_movement_family":
		var value any = []map[string]any{{"sport_type": "cycling"}}
		if f.Field != "sport_tuple" {
			value = []string{map[string]string{"sport_environment": "land", "sport_equipment_family": "bike", "sport_movement_family": "pedal"}[f.Field]}
		}
		a, b := map[string]any{"sport_type": "cycling", "sub_type": nil}, map[string]any{"sport_type": "stand_up_paddleboarding", "sub_type": nil}
		if op == "not_in" {
			a, b = b, a
		}
		return value, a, b
	case "has_sensor_type", "sensor_device_ids", "time_of_day", "has_tag", "tags":
		yes, no = []any{yes}, []any{no}
	case "has_segment_effort", "segment_effort_rank", "segment_effort_time_s":
		threshold := 5
		switch op {
		case "lt":
			threshold = 6
		case "gt":
			threshold = 4
		}
		if f.Field == "segment_effort_rank" {
			operand = map[string]any{"segment_id": testTarget, "rank": threshold}
		}
		if f.Field == "segment_effort_time_s" {
			operand = map[string]any{"segment_id": testTarget, "time_s": threshold}
		}
		yes, no = []map[string]any{{"segment_id": testTarget, "rank": 5, "elapsed_time_s": 5}}, []map[string]any{}
	}
	if f.ValueTypes[op] == "list" {
		operand = []any{operand}
	}
	switch op {
	case "is_null":
		operand, yes, no = nil, nil, yes
	case "is_not_null":
		operand, no = nil, nil
	case "neq", "not_in", "not_contains":
		yes, no = no, yes
	}
	if f.Field == "effective_min_temp_c" {
		return operand, map[string]any{key: yes, "min_temperature_c": nil}, map[string]any{key: no, "min_temperature_c": nil}
	}
	return operand, map[string]any{key: yes}, map[string]any{key: no}
}

func TestAvailabilityAndPhase(t *testing.T) {
	r := decisionRule(`[{"field":"tss","op":"gt","value":2}]`)
	input := map[string]any{"tss": nil, "computed_tss": 3}
	if d := Decide(r, input, true); d.Status != "matched" || input["tss"] != nil {
		t.Fatalf("computed fallback: %+v", d)
	}
	r.TriggerEvent = importTrigger
	if d := Decide(r, input, true); d.Status != "no_match" {
		t.Fatalf("import using computed fallback: %+v", d)
	}
	r.TriggerEvent = manualTrigger
	input["rule_unavailable_sources"] = []string{"load"}
	if d := Decide(r, input, true); d.Status != "skipped" {
		t.Fatalf("stale computed value: %+v", d)
	}
	input["tss"] = 0
	if d := Decide(r, input, true); d.Status != "no_match" {
		t.Fatalf("lost device zero: %+v", d)
	}
	input["rule_unavailable_sources"] = []string{"future"}
	if d := Decide(r, input, true); d.Status != "skipped" {
		t.Fatalf("unknown source: %+v", d)
	}
	for _, f := range Fields {
		if slices.Contains(f.Triggers, importTrigger) {
			continue
		}
		value, _, _ := conditionExamples(f, f.Operators[0])
		raw, _ := json.Marshal([]Condition{{Field: f.Field, Op: f.Operators[0], Value: value}})
		r := decisionRule(string(raw))
		r.TriggerEvent = importTrigger
		if err := NormalizeRule(&r, nil); err == nil {
			t.Errorf("import accepted %s", f.Field)
		}
	}
}

// Round-trip the editor's JSON through the persisted JSONB representation.
// The database driver returns objects with reordered keys and JSON numbers.
func TestCatalogPersistedWireFormat(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var owner string
	if err := tx.QueryRow(ctx, `INSERT INTO users(username,email,registration_source)
 VALUES('catalog-'||gen_random_uuid(),gen_random_uuid()||'@example.test','test') RETURNING id::text`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, owner); err != nil {
		t.Fatal(err)
	}
	for _, f := range Fields {
		for _, op := range f.Operators {
			value, match, miss := conditionExamples(f, op)
			body, err := json.Marshal([]Condition{{Field: f.Field, Op: op, Value: value}})
			if err != nil {
				t.Fatal(err)
			}
			r := decisionRule(string(body))
			r.TriggerEvent = f.Phase
			if r.TriggerEvent == gearTrigger {
				r.Actions = json.RawMessage(`[{"action":"notify","params":{"template":"Service"}}]`)
			}
			if err := NormalizeRule(&r, nil); err != nil {
				t.Fatal(err)
			}
			var stored model.AutomationRule
			if err := tx.QueryRow(ctx, `INSERT INTO automation_rules(user_id,name,trigger_event,conditions,conditions_logic,actions)
    VALUES($1,$2,$3,$4,$5,$6) RETURNING trigger_event,conditions,conditions_logic,actions`,
				owner, f.Field+"/"+op, r.TriggerEvent, r.Conditions, r.ConditionsLogic, r.Actions).Scan(&stored.TriggerEvent, &stored.Conditions, &stored.ConditionsLogic, &stored.Actions); err != nil {
				t.Fatalf("%s/%s: %v", f.Field, op, err)
			}
			if yes, no := Decide(stored, match, true), Decide(stored, miss, true); yes.Status != "matched" || no.Status != "no_match" {
				t.Fatalf("%s/%s after persistence: %+v %+v", f.Field, op, yes, no)
			}
		}
	}
}
