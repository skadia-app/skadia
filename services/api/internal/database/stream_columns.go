package database

import "github.com/skadia-app/skadia/services/api/internal/model"

// streamPointColumnsSQL is the column list of a full stream load, in the
// order of streamPointScanDest and streamResponseScanDest. GetStreams,
// getStreamPoints and the derived loads of the effective stream layer read
// exactly these columns.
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

// streamPointScanDest returns the scan destinations of streamPointColumnsSQL
// for one stream point.
func streamPointScanDest(s *model.StreamPoint) []any {
	return []any{
		// Core (10)
		&s.Time, &s.Lat, &s.Lng, &s.AltitudeM, &s.SpeedMS, &s.DistanceM,
		&s.HeartRate, &s.PowerW, &s.Cadence, &s.TemperatureC,
		// Running dynamics original (4)
		&s.GroundContactTimeMs, &s.VerticalOscillationMm, &s.StanceTimePercent, &s.LeftRightBalance,
		// Terrain & Movement (14)
		&s.RespirationRate, &s.StressLevel,
		&s.GradePct, &s.VerticalSpeedMs, &s.GpsAccuracyM,
		&s.Calories, &s.Resistance, &s.TotalCycles, &s.AccumulatedPowerW,
		&s.AbsolutePressurePa, &s.AscentRateMs, &s.TimeFromCourseS,
		&s.ActivityType, &s.DeviceIndex,
		// Running Dynamics extended (5)
		&s.StepLengthMm, &s.VerticalRatioPct, &s.StanceTimeBalancePct,
		&s.CycleLengthM, &s.FractionalCadence,
		// Pedal Analytics (7)
		&s.LeftTorqueEffectivenessPct, &s.RightTorqueEffectivenessPct,
		&s.LeftPedalSmoothnessPct, &s.RightPedalSmoothnessPct,
		&s.CombinedPedalSmoothnessPct,
		&s.LeftPcoMm, &s.RightPcoMm,
		// Power Phase (8)
		&s.LeftPowerPhaseStartDeg, &s.LeftPowerPhaseEndDeg,
		&s.LeftPowerPhasePeakStartDeg, &s.LeftPowerPhasePeakEndDeg,
		&s.RightPowerPhaseStartDeg, &s.RightPowerPhaseEndDeg,
		&s.RightPowerPhasePeakStartDeg, &s.RightPowerPhasePeakEndDeg,
		// Hemoglobin / Muscle Oxygen (6)
		&s.TotalHemoglobinConc, &s.TotalHemoglobinConcMin, &s.TotalHemoglobinConcMax,
		&s.SaturatedHemoglobinPct, &s.SaturatedHemoglobinPctMin, &s.SaturatedHemoglobinPctMax,
		// E-Bike (5)
		&s.MotorPowerW, &s.EbikeTravelRangeKm, &s.EbikeBatteryLevelPct,
		&s.EbikeAssistMode, &s.EbikeAssistLevelPct,
		// Health / Stress (4)
		&s.CoreTemperatureC, &s.EnhancedRespirationRate, &s.CurrentStress, &s.BatterySocPct,
		// MTB Metrics (2)
		&s.Grit, &s.Flow,
		// Garmin Stamina + GAP (3)
		&s.PotentialStamina, &s.Stamina, &s.GapSpeedMS,
		// Racket / Ball Sports (3)
		&s.StrokeType, &s.Zone, &s.BallSpeedMs,
		// Diving (12)
		&s.DepthM, &s.NextStopDepthM, &s.NextStopTimeS, &s.TimeToSurfaceS,
		&s.NdlTimeS, &s.CnsLoadPct, &s.N2LoadPct, &s.AirTimeRemainingS,
		&s.PressureSac, &s.VolumeSac, &s.Rmv, &s.Po2,
		// GPS Metadata (1)
		&s.Heading,
		// Developer Fields (1)
		&s.DeveloperFields,
		// Phase 4b — Developer Field promotions (5)
		&s.RadarVehicleCount, &s.RadarNearestRangeM, &s.RadarTotalCount,
		&s.RunningSmoothnessPct, &s.GlucoseMgDl,
	}
}

// streamResponseScanDest returns the scan destinations of
// streamPointColumnsSQL for one API stream row.
func streamResponseScanDest(s *model.StreamResponse) []any {
	return []any{
		// Core (10)
		&s.Time, &s.Lat, &s.Lng, &s.AltitudeM, &s.SpeedMS, &s.DistanceM,
		&s.HeartRate, &s.PowerW, &s.Cadence, &s.TemperatureC,
		// Running dynamics original (4)
		&s.GroundContactTimeMs, &s.VerticalOscillationMm, &s.StanceTimePercent, &s.LeftRightBalance,
		// Terrain & Movement (14)
		&s.RespirationRate, &s.StressLevel,
		&s.GradePct, &s.VerticalSpeedMs, &s.GpsAccuracyM,
		&s.Calories, &s.Resistance, &s.TotalCycles, &s.AccumulatedPowerW,
		&s.AbsolutePressurePa, &s.AscentRateMs, &s.TimeFromCourseS,
		&s.ActivityType, &s.DeviceIndex,
		// Running Dynamics extended (5)
		&s.StepLengthMm, &s.VerticalRatioPct, &s.StanceTimeBalancePct,
		&s.CycleLengthM, &s.FractionalCadence,
		// Pedal Analytics (7)
		&s.LeftTorqueEffectivenessPct, &s.RightTorqueEffectivenessPct,
		&s.LeftPedalSmoothnessPct, &s.RightPedalSmoothnessPct,
		&s.CombinedPedalSmoothnessPct,
		&s.LeftPcoMm, &s.RightPcoMm,
		// Power Phase (8)
		&s.LeftPowerPhaseStartDeg, &s.LeftPowerPhaseEndDeg,
		&s.LeftPowerPhasePeakStartDeg, &s.LeftPowerPhasePeakEndDeg,
		&s.RightPowerPhaseStartDeg, &s.RightPowerPhaseEndDeg,
		&s.RightPowerPhasePeakStartDeg, &s.RightPowerPhasePeakEndDeg,
		// Hemoglobin / Muscle Oxygen (6)
		&s.TotalHemoglobinConc, &s.TotalHemoglobinConcMin, &s.TotalHemoglobinConcMax,
		&s.SaturatedHemoglobinPct, &s.SaturatedHemoglobinPctMin, &s.SaturatedHemoglobinPctMax,
		// E-Bike (5)
		&s.MotorPowerW, &s.EbikeTravelRangeKm, &s.EbikeBatteryLevelPct,
		&s.EbikeAssistMode, &s.EbikeAssistLevelPct,
		// Health / Stress (4)
		&s.CoreTemperatureC, &s.EnhancedRespirationRate, &s.CurrentStress, &s.BatterySocPct,
		// MTB Metrics (2)
		&s.Grit, &s.Flow,
		// Garmin Stamina + GAP (3)
		&s.PotentialStamina, &s.Stamina, &s.GapSpeedMS,
		// Racket / Ball Sports (3)
		&s.StrokeType, &s.Zone, &s.BallSpeedMs,
		// Diving (12)
		&s.DepthM, &s.NextStopDepthM, &s.NextStopTimeS, &s.TimeToSurfaceS,
		&s.NdlTimeS, &s.CnsLoadPct, &s.N2LoadPct, &s.AirTimeRemainingS,
		&s.PressureSac, &s.VolumeSac, &s.Rmv, &s.Po2,
		// GPS Metadata (1)
		&s.Heading,
		// Developer Fields (1)
		&s.DeveloperFields,
		// Phase 4b — Developer Field promotions (5)
		&s.RadarVehicleCount, &s.RadarNearestRangeM, &s.RadarTotalCount,
		&s.RunningSmoothnessPct, &s.GlucoseMgDl,
	}
}
