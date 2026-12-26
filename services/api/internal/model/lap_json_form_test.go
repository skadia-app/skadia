package model

import (
	"encoding/json"
	"reflect"
	"testing"
)

func checkLapJSON(t *testing.T, lap any, want string) {
	t.Helper()
	got, err := json.Marshal(lap)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("serialized %T changed\n got: %s\nwant: %s", lap, got, want)
	}
}

func TestLapResponseKeepsItsJSONForm(t *testing.T) {
	// An empty array is omitted like a missing one. A recorded zero survives.
	var lap LapResponse
	lap.StrokeCount = []int32{}
	checkLapJSON(t, lap, `{"id":"","lap_index":0}`)
	lap.TotalTimerTimeS = new(0.0)
	lap.TotalCycles = new(int32(0))
	checkLapJSON(t, lap, `{"id":"","lap_index":0,"timer_time_s":0,"total_cycles":0}`)

	// Populate every optional field so the snapshot covers names and order.
	fill(reflect.ValueOf(&lap).Elem())
	checkLapJSON(t, lap, wantLapResponseJSON)
}

func TestLapRecordKeepsItsJSONForm(t *testing.T) {
	var lap LapRecord
	fill(reflect.ValueOf(&lap).Elem())
	lap.Sport = ""
	lap.TotalTimerTimeS = 0
	checkLapJSON(t, lap, wantLapRecordJSON)

	// ActivityData includes the lap's plain fields, but never its extended metrics.
	var decoded LapRecord
	if err := json.Unmarshal([]byte(wantLapRecordJSON), &decoded); err != nil {
		t.Fatal(err)
	}
	checkLapJSON(t, decoded, wantLapRecordJSON)
	if err := json.Unmarshal([]byte(`{"total_cycles":12,"StrokeCount":[3]}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.TotalCycles != nil || decoded.StrokeCount != nil {
		t.Error("record accepted extended metrics from JSON")
	}
}

const wantLapResponseJSON = `{"id":"x","lap_index":1,"start_time":"0001-01-01T00:00:00Z","end_time":"0001-01-01T00:00:00Z",` +
	`"lap_trigger":"x","sport":"x","sub_sport":"x","elapsed_time_s":0,"timer_time_s":0,"moving_time_s":0,` +
	`"distance_m":0,"total_ascent_m":0,"total_descent_m":0,"total_calories":0,"avg_speed_ms":0,` +
	`"max_speed_ms":0,"avg_heart_rate":0,"max_heart_rate":0,"min_heart_rate":0,"avg_cadence":0,"max_cadence":0,` +
	`"avg_power_w":0,"max_power_w":0,"normalized_power_w":0,"avg_temperature_c":0,"start_lat":0,"start_lng":0,` +
	`"end_lat":0,"end_lng":0,"total_work_j":0,"intensity":"x","swim_stroke":"x","num_lengths":0,` +
	`"num_active_lengths":0,"avg_altitude_m":0,"max_altitude_m":0,"min_altitude_m":0,"total_cycles":0,` +
	`"total_fat_calories":0,"avg_stroke_distance_m":0,"first_length_index":0,"avg_fractional_cadence":0,` +
	`"max_fractional_cadence":0,"total_fractional_cycles":0,"stroke_count":[0],"zone_count":[0],` +
	`"avg_vertical_oscillation_mm":0,"avg_stance_time_ms":0,"avg_stance_time_pct":0,` +
	`"avg_stance_time_balance_pct":0,"avg_step_length_mm":0,"avg_vertical_ratio_pct":0,"avg_grade_pct":0,` +
	`"avg_pos_grade_pct":0,"avg_neg_grade_pct":0,"max_pos_grade_pct":0,"max_neg_grade_pct":0,` +
	`"avg_pos_vertical_speed_ms":0,"avg_neg_vertical_speed_ms":0,"max_pos_vertical_speed_ms":0,` +
	`"max_neg_vertical_speed_ms":0,"avg_vam_ms":0,"max_temperature_c":0,"min_temperature_c":0,` +
	`"avg_core_temperature_c":0,"min_core_temperature_c":0,"max_core_temperature_c":0,` +
	`"avg_left_torque_effectiveness_pct":0,"avg_right_torque_effectiveness_pct":0,` +
	`"avg_left_pedal_smoothness_pct":0,"avg_right_pedal_smoothness_pct":0,` +
	`"avg_combined_pedal_smoothness_pct":0,"avg_left_pco_mm":0,"avg_right_pco_mm":0,` +
	`"avg_left_power_phase_start_deg":0,"avg_left_power_phase_end_deg":0,` +
	`"avg_left_power_phase_peak_start_deg":0,"avg_left_power_phase_peak_end_deg":0,` +
	`"avg_right_power_phase_start_deg":0,"avg_right_power_phase_end_deg":0,` +
	`"avg_right_power_phase_peak_start_deg":0,"avg_right_power_phase_peak_end_deg":0,` +
	`"avg_power_position_w":[0],"max_power_position_w":[0],"avg_cadence_position":[0],` +
	`"max_cadence_position":[0],"time_standing_s":0,"stand_count":0,"left_right_balance":0,` +
	`"avg_lev_motor_power_w":0,"max_lev_motor_power_w":0,"lev_battery_consumption_pct":0,"total_grit":0,` +
	`"total_flow":0,"avg_grit":0,"avg_flow":0,"jump_count":0,"player_score":0,"opponent_score":0,` +
	`"avg_total_hemoglobin_conc":[0],"min_total_hemoglobin_conc":[0],"max_total_hemoglobin_conc":[0],` +
	`"avg_saturated_hemoglobin_pct":[0],"min_saturated_hemoglobin_pct":[0],"max_saturated_hemoglobin_pct":[0],` +
	`"avg_depth_m":0,"max_depth_m":0,"avg_respiration_rate":0,"max_respiration_rate":0,` +
	`"total_fractional_ascent_m":0,"total_fractional_descent_m":0,"repetition_num":0,"wkt_step_index":0,` +
	`"event_group":0,"gps_accuracy_m":0}`

const wantLapRecordJSON = `{"ID":"x","MessageIndex":1,"StartTime":"2026-01-01T00:00:00Z","EndTime":"2026-01-01T00:00:00Z",` +
	`"LapTrigger":"x","Sport":"","SubSport":"x","TotalElapsedTimeS":1,"TotalTimerTimeS":0,"HasTimer":true,` +
	`"TotalMovingTimeS":1,"TotalDistanceM":1,"TotalAscentM":1,"TotalDescentM":1,"TotalCalories":1,` +
	`"AvgSpeedMS":1,"MaxSpeedMS":1,"AvgHeartRate":1,"MaxHeartRate":1,"MinHeartRate":1,"AvgCadence":1,` +
	`"MaxCadence":1,"AvgPowerW":1,"MaxPowerW":1,"NormalizedPowerW":1,"AvgTemperatureC":1,"StartLat":1,` +
	`"StartLng":1,"EndLat":1,"EndLng":1,"TotalWorkJ":1,"Intensity":"x","SwimStroke":"x","NumLengths":1,` +
	`"NumActiveLengths":1,"AvgAltitudeM":1,"MaxAltitudeM":1,"MinAltitudeM":1}`
