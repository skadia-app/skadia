package database

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// streamPointColumnsSQL is the column list of a stream point, in the order of
// streamPointScanDest. GetStreams, getStreamPoints and the derived loads of the
// effective stream layer read exactly these columns, copyStreams writes them.
const streamPointColumnsSQL = `
	time, lat, lng, altitude_m, speed_ms, distance_m,
	heart_rate, power_w, cadence, temperature_c,
	ground_contact_time_ms, vertical_oscillation_mm, stance_time_percent, left_right_balance,
	respiration_rate, stress_level,
	grade_pct, vertical_speed_ms, gps_accuracy_m,
	calories, resistance, total_cycles, accumulated_power_w,
	absolute_pressure_pa, ascent_rate_ms, time_from_course_s,
	activity_type, device_index,
	step_length_mm, vertical_ratio_pct, stance_time_balance_pct,
	cycle_length_m, fractional_cadence,
	left_torque_effectiveness_pct, right_torque_effectiveness_pct,
	left_pedal_smoothness_pct, right_pedal_smoothness_pct,
	combined_pedal_smoothness_pct,
	left_pco_mm, right_pco_mm,
	left_power_phase_start_deg, left_power_phase_end_deg,
	left_power_phase_peak_start_deg, left_power_phase_peak_end_deg,
	right_power_phase_start_deg, right_power_phase_end_deg,
	right_power_phase_peak_start_deg, right_power_phase_peak_end_deg,
	total_hemoglobin_conc, total_hemoglobin_conc_min, total_hemoglobin_conc_max,
	saturated_hemoglobin_pct, saturated_hemoglobin_pct_min, saturated_hemoglobin_pct_max,
	motor_power_w, ebike_travel_range_km, ebike_battery_level_pct,
	ebike_assist_mode, ebike_assist_level_pct,
	core_temperature_c, enhanced_respiration_rate, current_stress, battery_soc_pct,
	grit, flow,
	potential_stamina, stamina, gap_speed_ms,
	stroke_type, zone, ball_speed_ms,
	depth_m, next_stop_depth_m, next_stop_time_s, time_to_surface_s,
	ndl_time_s, cns_load_pct, n2_load_pct, air_time_remaining_s,
	pressure_sac, volume_sac, rmv, po2,
	heading,
	developer_fields,
	radar_vehicle_count, radar_nearest_range_m, radar_total_count,
	running_smoothness_pct, glucose_mg_dl`

// streamDeveloperFieldsIndex is the position of developer_fields, the one column
// that is stored in another form than the field holds.
var streamDeveloperFieldsIndex = slices.Index(sqlColumnNames(streamPointColumnsSQL), "developer_fields")

// streamPointScanDest returns the fields of one stream point in the order of
// streamPointColumnsSQL, as scan destinations and as the values to write.
func streamPointScanDest(s *model.StreamPoint) []any {
	return []any{
		// Core
		&s.Time, &s.Lat, &s.Lng, &s.AltitudeM, &s.SpeedMS, &s.DistanceM,
		&s.HeartRate, &s.PowerW, &s.Cadence, &s.TemperatureC,
		// Running Dynamics
		&s.GroundContactTimeMs, &s.VerticalOscillationMm, &s.StanceTimePercent, &s.LeftRightBalance,
		// Respiration, Stress, Terrain & Movement
		&s.RespirationRate, &s.StressLevel,
		&s.GradePct, &s.VerticalSpeedMs, &s.GpsAccuracyM,
		&s.Calories, &s.Resistance, &s.TotalCycles, &s.AccumulatedPowerW,
		&s.AbsolutePressurePa, &s.AscentRateMs, &s.TimeFromCourseS,
		&s.ActivityType, &s.DeviceIndex,
		// Running Dynamics extended
		&s.StepLengthMm, &s.VerticalRatioPct, &s.StanceTimeBalancePct,
		&s.CycleLengthM, &s.FractionalCadence,
		// Pedal Analytics
		&s.LeftTorqueEffectivenessPct, &s.RightTorqueEffectivenessPct,
		&s.LeftPedalSmoothnessPct, &s.RightPedalSmoothnessPct,
		&s.CombinedPedalSmoothnessPct,
		&s.LeftPcoMm, &s.RightPcoMm,
		// Power Phase
		&s.LeftPowerPhaseStartDeg, &s.LeftPowerPhaseEndDeg,
		&s.LeftPowerPhasePeakStartDeg, &s.LeftPowerPhasePeakEndDeg,
		&s.RightPowerPhaseStartDeg, &s.RightPowerPhaseEndDeg,
		&s.RightPowerPhasePeakStartDeg, &s.RightPowerPhasePeakEndDeg,
		// Hemoglobin / Muscle Oxygen
		&s.TotalHemoglobinConc, &s.TotalHemoglobinConcMin, &s.TotalHemoglobinConcMax,
		&s.SaturatedHemoglobinPct, &s.SaturatedHemoglobinPctMin, &s.SaturatedHemoglobinPctMax,
		// E-Bike
		&s.MotorPowerW, &s.EbikeTravelRangeKm, &s.EbikeBatteryLevelPct,
		&s.EbikeAssistMode, &s.EbikeAssistLevelPct,
		// Health / Stress
		&s.CoreTemperatureC, &s.EnhancedRespirationRate, &s.CurrentStress, &s.BatterySocPct,
		// MTB Metrics
		&s.Grit, &s.Flow,
		// Garmin Stamina + GAP
		&s.PotentialStamina, &s.Stamina, &s.GapSpeedMS,
		// Racket / Ball Sports
		&s.StrokeType, &s.Zone, &s.BallSpeedMs,
		// Diving
		&s.DepthM, &s.NextStopDepthM, &s.NextStopTimeS, &s.TimeToSurfaceS,
		&s.NdlTimeS, &s.CnsLoadPct, &s.N2LoadPct, &s.AirTimeRemainingS,
		&s.PressureSac, &s.VolumeSac, &s.Rmv, &s.Po2,
		// GPS Metadata
		&s.Heading,
		// Developer Fields
		&s.DeveloperFields,
		// Developer Field promotions
		&s.RadarVehicleCount, &s.RadarNearestRangeM, &s.RadarTotalCount,
		&s.RunningSmoothnessPct, &s.GlucoseMgDl,
	}
}

// streamResponseScanDest returns the scan destinations of
// streamPointColumnsSQL for one API stream row.
func streamResponseScanDest(s *model.StreamResponse) []any {
	return streamPointScanDest((*model.StreamPoint)(s))
}
