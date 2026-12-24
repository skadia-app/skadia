package model

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// fillStreamFields sets every pointer field of a stream struct to a zero
// value, so that omitempty keeps the key in the serialized form.
func fillStreamFields(v reflect.Value) {
	for _, f := range v.Fields() {
		if f.Kind() == reflect.Pointer {
			f.Set(reflect.New(f.Type().Elem()))
		}
	}
}

// TestStreamResponseKeepsItsJSONForm pins the serialized form of an API stream
// row: key names, key order and which fields are left out. StreamPoint defines
// all three.
func TestStreamResponseKeepsItsJSONForm(t *testing.T) {
	ts := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	response := StreamResponse{
		Time:                  ts,
		DeveloperFields:       map[string]any{"demo_field": 1},
		DeveloperFieldsFormat: DeveloperFieldsFormatScaled,
	}
	fillStreamFields(reflect.ValueOf(&response).Elem())

	got, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(got) != wantStreamResponseJSON {
		t.Errorf("serialized form changed\n got: %s\nwant: %s", got, wantStreamResponseJSON)
	}

	// A point without optional values serializes to its time alone.
	empty, err := json.Marshal(StreamResponse{Time: ts})
	if err != nil {
		t.Fatalf("marshal empty response: %v", err)
	}
	if want := `{"time":"2001-02-03T04:05:06Z"}`; string(empty) != want {
		t.Errorf("empty StreamResponse = %s, want %s", empty, want)
	}
}

const wantStreamResponseJSON = `{"time":"2001-02-03T04:05:06Z","lat":0,"lng":0,"altitude_m":0,"speed_ms":0,"distance_m":0,"heart_rate":0,"power_w":0,"cadence":0,"temperature_c":0,"respiration_rate":0,"stress_level":0,"ground_contact_time_ms":0,"vertical_oscillation_mm":0,"stance_time_percent":0,"left_right_balance":0,"grade_pct":0,"vertical_speed_ms":0,"gps_accuracy_m":0,"calories":0,"resistance":0,"total_cycles":0,"accumulated_power_w":0,"absolute_pressure_pa":0,"ascent_rate_ms":0,"time_from_course_s":0,"activity_type":0,"device_index":0,"step_length_mm":0,"vertical_ratio_pct":0,"stance_time_balance_pct":0,"cycle_length_m":0,"fractional_cadence":0,"left_torque_effectiveness_pct":0,"right_torque_effectiveness_pct":0,"left_pedal_smoothness_pct":0,"right_pedal_smoothness_pct":0,"combined_pedal_smoothness_pct":0,"left_pco_mm":0,"right_pco_mm":0,"left_power_phase_start_deg":0,"left_power_phase_end_deg":0,"left_power_phase_peak_start_deg":0,"left_power_phase_peak_end_deg":0,"right_power_phase_start_deg":0,"right_power_phase_end_deg":0,"right_power_phase_peak_start_deg":0,"right_power_phase_peak_end_deg":0,"total_hemoglobin_conc":0,"total_hemoglobin_conc_min":0,"total_hemoglobin_conc_max":0,"saturated_hemoglobin_pct":0,"saturated_hemoglobin_pct_min":0,"saturated_hemoglobin_pct_max":0,"motor_power_w":0,"ebike_travel_range_km":0,"ebike_battery_level_pct":0,"ebike_assist_mode":0,"ebike_assist_level_pct":0,"core_temperature_c":0,"enhanced_respiration_rate":0,"current_stress":0,"battery_soc_pct":0,"grit":0,"flow":0,"potential_stamina":0,"stamina":0,"gap_speed_ms":0,"stroke_type":0,"zone":0,"ball_speed_ms":0,"depth_m":0,"next_stop_depth_m":0,"next_stop_time_s":0,"time_to_surface_s":0,"ndl_time_s":0,"cns_load_pct":0,"n2_load_pct":0,"air_time_remaining_s":0,"pressure_sac":0,"volume_sac":0,"rmv":0,"po2":0,"heading":0,"radar_vehicle_count":0,"radar_nearest_range_m":0,"radar_total_count":0,"running_smoothness_pct":0,"glucose_mg_dl":0,"developer_fields":{"demo_field":1}}`
