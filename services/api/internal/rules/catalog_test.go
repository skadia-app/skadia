package rules

import (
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
	for _, key := range strings.Fields(originalFields) {
		if _, ok := fieldIndex[key]; !ok {
			t.Errorf("original editor field %q is missing", key)
		}
	}
}
