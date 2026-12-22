package model

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// RecordingKind is what the power rule has to know about a recording besides
// its points (activityutil.FillPower).
type RecordingKind struct {
	// Merged marks an activity merged from several recordings.
	Merged bool
	// OnFoot marks a sport on foot, where a foot pod wins over the watch.
	OnFoot bool
}

// NewRecordingKind returns the kind of an activity with the given sport.
func NewRecordingKind(merged bool, sportType string) RecordingKind {
	return RecordingKind{Merged: merged, OnFoot: sport.OnFoot(sportType)}
}

// DeveloperPowerField is the developer field that holds the power of a foot pod
// or of another additional sensor.
const DeveloperPowerField = "Power"

// BestEffortPoint provides the minimal fields needed for best-effort computation.
// Implemented by both StreamPoint (full) and StreamPointLight (lightweight).
type BestEffortPoint interface {
	BETime() time.Time
	BEDistanceM() *float64
	BEAltitudeM() *float64
	BEPowerW() *int16
	BEGpsAccuracyM() *int16
}

// StreamPoint is a single time-series data point.
// Pointer fields indicate optional/missing values.
type StreamPoint struct {
	Time            time.Time
	Lat             *float64
	Lng             *float64
	AltitudeM       *float64
	SpeedMS         *float64
	DistanceM       *float64
	HeartRate       *int16
	PowerW          *int16
	Cadence         *int16
	TemperatureC    *int16
	RespirationRate *int16
	StressLevel     *int16
	// Running dynamics (from FIT record messages)
	GroundContactTimeMs   *int16   // stance_time, Scale: 10 → ms
	VerticalOscillationMm *int16   // vertical_oscillation, Scale: 10 → mm
	StanceTimePercent     *float32 // stance_time_percent, Scale: 100 → %
	LeftRightBalance      *int16   // left_right_balance masked value (0–100)
	// FIT SDK — Terrain & Movement
	GradePct           *float64 `json:"grade_pct,omitempty"`
	VerticalSpeedMs    *float64 `json:"vertical_speed_ms,omitempty"`
	GpsAccuracyM       *int16   `json:"gps_accuracy_m,omitempty"`
	Calories           *int32   `json:"calories,omitempty"`
	Resistance         *int16   `json:"resistance,omitempty"`
	TotalCycles        *int32   `json:"total_cycles,omitempty"`
	AccumulatedPowerW  *int32   `json:"accumulated_power_w,omitempty"`
	AbsolutePressurePa *int32   `json:"absolute_pressure_pa,omitempty"`
	AscentRateMs       *float64 `json:"ascent_rate_ms,omitempty"`
	TimeFromCourseS    *float64 `json:"time_from_course_s,omitempty"`
	ActivityType       *int16   `json:"activity_type,omitempty"`
	DeviceIndex        *int16   `json:"device_index,omitempty"`
	// FIT SDK — Running Dynamics (extended)
	StepLengthMm         *float64 `json:"step_length_mm,omitempty"`
	VerticalRatioPct     *float64 `json:"vertical_ratio_pct,omitempty"`
	StanceTimeBalancePct *float64 `json:"stance_time_balance_pct,omitempty"`
	CycleLengthM         *float64 `json:"cycle_length_m,omitempty"`
	FractionalCadence    *float64 `json:"fractional_cadence,omitempty"`
	// FIT SDK — Pedal Analytics
	LeftTorqueEffectivenessPct  *float64 `json:"left_torque_effectiveness_pct,omitempty"`
	RightTorqueEffectivenessPct *float64 `json:"right_torque_effectiveness_pct,omitempty"`
	LeftPedalSmoothnessPct      *float64 `json:"left_pedal_smoothness_pct,omitempty"`
	RightPedalSmoothnessPct     *float64 `json:"right_pedal_smoothness_pct,omitempty"`
	CombinedPedalSmoothnessPct  *float64 `json:"combined_pedal_smoothness_pct,omitempty"`
	LeftPcoMm                   *int16   `json:"left_pco_mm,omitempty"`
	RightPcoMm                  *int16   `json:"right_pco_mm,omitempty"`
	// FIT SDK — Power Phase
	LeftPowerPhaseStartDeg      *float64 `json:"left_power_phase_start_deg,omitempty"`
	LeftPowerPhaseEndDeg        *float64 `json:"left_power_phase_end_deg,omitempty"`
	LeftPowerPhasePeakStartDeg  *float64 `json:"left_power_phase_peak_start_deg,omitempty"`
	LeftPowerPhasePeakEndDeg    *float64 `json:"left_power_phase_peak_end_deg,omitempty"`
	RightPowerPhaseStartDeg     *float64 `json:"right_power_phase_start_deg,omitempty"`
	RightPowerPhaseEndDeg       *float64 `json:"right_power_phase_end_deg,omitempty"`
	RightPowerPhasePeakStartDeg *float64 `json:"right_power_phase_peak_start_deg,omitempty"`
	RightPowerPhasePeakEndDeg   *float64 `json:"right_power_phase_peak_end_deg,omitempty"`
	// FIT SDK — Hemoglobin / Muscle Oxygen
	TotalHemoglobinConc       *float64 `json:"total_hemoglobin_conc,omitempty"`
	TotalHemoglobinConcMin    *float64 `json:"total_hemoglobin_conc_min,omitempty"`
	TotalHemoglobinConcMax    *float64 `json:"total_hemoglobin_conc_max,omitempty"`
	SaturatedHemoglobinPct    *float64 `json:"saturated_hemoglobin_pct,omitempty"`
	SaturatedHemoglobinPctMin *float64 `json:"saturated_hemoglobin_pct_min,omitempty"`
	SaturatedHemoglobinPctMax *float64 `json:"saturated_hemoglobin_pct_max,omitempty"`
	// FIT SDK — E-Bike
	MotorPowerW          *int32 `json:"motor_power_w,omitempty"`
	EbikeTravelRangeKm   *int32 `json:"ebike_travel_range_km,omitempty"`
	EbikeBatteryLevelPct *int16 `json:"ebike_battery_level_pct,omitempty"`
	EbikeAssistMode      *int16 `json:"ebike_assist_mode,omitempty"`
	EbikeAssistLevelPct  *int16 `json:"ebike_assist_level_pct,omitempty"`
	// FIT SDK — Health / Stress
	CoreTemperatureC        *float64 `json:"core_temperature_c,omitempty"`
	EnhancedRespirationRate *float64 `json:"enhanced_respiration_rate,omitempty"`
	CurrentStress           *float64 `json:"current_stress,omitempty"`
	BatterySocPct           *float64 `json:"battery_soc_pct,omitempty"`
	// FIT SDK — MTB Metrics
	Grit *float64 `json:"grit,omitempty"`
	Flow *float64 `json:"flow,omitempty"`
	// Garmin Stamina (undocumented record fields 137/138, 0-100%)
	PotentialStamina *int16 `json:"potential_stamina,omitempty"`
	Stamina          *int16 `json:"stamina,omitempty"`
	// Garmin GAP (undocumented record field 140, m/s)
	GapSpeedMS *float64 `json:"gap_speed_ms,omitempty"`
	// FIT SDK — Racket / Ball Sports
	StrokeType  *int16   `json:"stroke_type,omitempty"`
	Zone        *int16   `json:"zone,omitempty"`
	BallSpeedMs *float64 `json:"ball_speed_ms,omitempty"`
	// FIT SDK — Diving
	DepthM            *float64 `json:"depth_m,omitempty"`
	NextStopDepthM    *float64 `json:"next_stop_depth_m,omitempty"`
	NextStopTimeS     *int32   `json:"next_stop_time_s,omitempty"`
	TimeToSurfaceS    *int32   `json:"time_to_surface_s,omitempty"`
	NdlTimeS          *int32   `json:"ndl_time_s,omitempty"`
	CnsLoadPct        *int16   `json:"cns_load_pct,omitempty"`
	N2LoadPct         *int32   `json:"n2_load_pct,omitempty"`
	AirTimeRemainingS *int32   `json:"air_time_remaining_s,omitempty"`
	PressureSac       *float64 `json:"pressure_sac,omitempty"`
	VolumeSac         *float64 `json:"volume_sac,omitempty"`
	Rmv               *float64 `json:"rmv,omitempty"`
	Po2               *float64 `json:"po2,omitempty"`
	// FIT SDK — GPS Metadata
	Heading *float32 `json:"heading,omitempty"`
	// Phase 4b — Developer Field promotions
	RadarVehicleCount    *int16   `json:"radar_vehicle_count,omitempty"`
	RadarNearestRangeM   *int16   `json:"radar_nearest_range_m,omitempty"`
	RadarTotalCount      *int16   `json:"radar_total_count,omitempty"`
	RunningSmoothnessPct *float64 `json:"running_smoothness_pct,omitempty"`
	GlucoseMgDl          *float64 `json:"glucose_mg_dl,omitempty"`
	// FIT SDK — Developer Fields
	DeveloperFields map[string]any `json:"developer_fields,omitempty"`
	// DeveloperFieldsFormat is the stored format version of DeveloperFields:
	// 0 for legacy values, DeveloperFieldsFormatScaled for integer values with
	// the FIT developer field Scale and Offset applied. The FIT importer sets
	// it; storage persists it as DeveloperFieldsFormatKey inside the JSONB
	// column and restores it on read, so rewrites keep the stored version.
	DeveloperFieldsFormat int `json:"-"`
}

// DeveloperFieldsFormatKey is a reserved key inside
// activity_streams.developer_fields that records the format of the stored
// values. Rows without it hold legacy values; rows with
// DeveloperFieldsFormatScaled hold integer values with Scale and Offset
// applied. The key never appears in StreamPoint.DeveloperFields or in API
// responses, and FIT developer fields with this name are not imported.
const DeveloperFieldsFormatKey = "_skadia_format"

// DeveloperFieldsFormatScaled is the DeveloperFieldsFormatKey value for rows
// whose integer developer field values have Scale and Offset applied.
const DeveloperFieldsFormatScaled = 1

// BestEffortPoint methods on StreamPoint.
func (p StreamPoint) BETime() time.Time      { return p.Time }
func (p StreamPoint) BEDistanceM() *float64  { return p.DistanceM }
func (p StreamPoint) BEAltitudeM() *float64  { return p.AltitudeM }
func (p StreamPoint) BEPowerW() *int16       { return p.PowerW }
func (p StreamPoint) BEGpsAccuracyM() *int16 { return p.GpsAccuracyM }

// StreamPointLight is a minimal projection of activity_streams used by
// RecalcAll. Only the 5 columns accessed by the compute functions are fetched,
// reducing network/memory overhead by ~16× vs StreamPoint.
//
// Integration complete: Compute* functions use the BestEffortPoint generic
// interface, and RecalcAll passes []StreamPointLight directly.
type StreamPointLight struct {
	Time      time.Time
	DistanceM *float64
	AltitudeM *float64
	PowerW    *int16
	// DeveloperPowerW is the developer field DeveloperPowerField.
	DeveloperPowerW *float64
	GpsAccuracyM    *int16
}

// BestEffortPoint methods on StreamPointLight.
func (p StreamPointLight) BETime() time.Time      { return p.Time }
func (p StreamPointLight) BEDistanceM() *float64  { return p.DistanceM }
func (p StreamPointLight) BEAltitudeM() *float64  { return p.AltitudeM }
func (p StreamPointLight) BEPowerW() *int16       { return p.PowerW }
func (p StreamPointLight) BEGpsAccuracyM() *int16 { return p.GpsAccuracyM }

// StreamResponse is the API response for the streams endpoint.
type StreamResponse struct {
	Time            time.Time `json:"time"`
	Lat             *float64  `json:"lat,omitempty"`
	Lng             *float64  `json:"lng,omitempty"`
	AltitudeM       *float64  `json:"altitude_m,omitempty"`
	SpeedMS         *float64  `json:"speed_ms,omitempty"`
	DistanceM       *float64  `json:"distance_m,omitempty"`
	HeartRate       *int16    `json:"heart_rate,omitempty"`
	PowerW          *int16    `json:"power_w,omitempty"`
	Cadence         *int16    `json:"cadence,omitempty"`
	TemperatureC    *int16    `json:"temperature_c,omitempty"`
	RespirationRate *int16    `json:"respiration_rate,omitempty"`
	StressLevel     *int16    `json:"stress_level,omitempty"`
	// Running dynamics
	GroundContactTimeMs   *int16   `json:"ground_contact_time_ms,omitempty"`
	VerticalOscillationMm *int16   `json:"vertical_oscillation_mm,omitempty"`
	StanceTimePercent     *float32 `json:"stance_time_percent,omitempty"`
	LeftRightBalance      *int16   `json:"left_right_balance,omitempty"`
	// FIT SDK — Terrain & Movement
	GradePct           *float64 `json:"grade_pct,omitempty"`
	VerticalSpeedMs    *float64 `json:"vertical_speed_ms,omitempty"`
	GpsAccuracyM       *int16   `json:"gps_accuracy_m,omitempty"`
	Calories           *int32   `json:"calories,omitempty"`
	Resistance         *int16   `json:"resistance,omitempty"`
	TotalCycles        *int32   `json:"total_cycles,omitempty"`
	AccumulatedPowerW  *int32   `json:"accumulated_power_w,omitempty"`
	AbsolutePressurePa *int32   `json:"absolute_pressure_pa,omitempty"`
	AscentRateMs       *float64 `json:"ascent_rate_ms,omitempty"`
	TimeFromCourseS    *float64 `json:"time_from_course_s,omitempty"`
	ActivityType       *int16   `json:"activity_type,omitempty"`
	DeviceIndex        *int16   `json:"device_index,omitempty"`
	// FIT SDK — Running Dynamics (extended)
	StepLengthMm         *float64 `json:"step_length_mm,omitempty"`
	VerticalRatioPct     *float64 `json:"vertical_ratio_pct,omitempty"`
	StanceTimeBalancePct *float64 `json:"stance_time_balance_pct,omitempty"`
	CycleLengthM         *float64 `json:"cycle_length_m,omitempty"`
	FractionalCadence    *float64 `json:"fractional_cadence,omitempty"`
	// FIT SDK — Pedal Analytics
	LeftTorqueEffectivenessPct  *float64 `json:"left_torque_effectiveness_pct,omitempty"`
	RightTorqueEffectivenessPct *float64 `json:"right_torque_effectiveness_pct,omitempty"`
	LeftPedalSmoothnessPct      *float64 `json:"left_pedal_smoothness_pct,omitempty"`
	RightPedalSmoothnessPct     *float64 `json:"right_pedal_smoothness_pct,omitempty"`
	CombinedPedalSmoothnessPct  *float64 `json:"combined_pedal_smoothness_pct,omitempty"`
	LeftPcoMm                   *int16   `json:"left_pco_mm,omitempty"`
	RightPcoMm                  *int16   `json:"right_pco_mm,omitempty"`
	// FIT SDK — Power Phase
	LeftPowerPhaseStartDeg      *float64 `json:"left_power_phase_start_deg,omitempty"`
	LeftPowerPhaseEndDeg        *float64 `json:"left_power_phase_end_deg,omitempty"`
	LeftPowerPhasePeakStartDeg  *float64 `json:"left_power_phase_peak_start_deg,omitempty"`
	LeftPowerPhasePeakEndDeg    *float64 `json:"left_power_phase_peak_end_deg,omitempty"`
	RightPowerPhaseStartDeg     *float64 `json:"right_power_phase_start_deg,omitempty"`
	RightPowerPhaseEndDeg       *float64 `json:"right_power_phase_end_deg,omitempty"`
	RightPowerPhasePeakStartDeg *float64 `json:"right_power_phase_peak_start_deg,omitempty"`
	RightPowerPhasePeakEndDeg   *float64 `json:"right_power_phase_peak_end_deg,omitempty"`
	// FIT SDK — Hemoglobin / Muscle Oxygen
	TotalHemoglobinConc       *float64 `json:"total_hemoglobin_conc,omitempty"`
	TotalHemoglobinConcMin    *float64 `json:"total_hemoglobin_conc_min,omitempty"`
	TotalHemoglobinConcMax    *float64 `json:"total_hemoglobin_conc_max,omitempty"`
	SaturatedHemoglobinPct    *float64 `json:"saturated_hemoglobin_pct,omitempty"`
	SaturatedHemoglobinPctMin *float64 `json:"saturated_hemoglobin_pct_min,omitempty"`
	SaturatedHemoglobinPctMax *float64 `json:"saturated_hemoglobin_pct_max,omitempty"`
	// FIT SDK — E-Bike
	MotorPowerW          *int32 `json:"motor_power_w,omitempty"`
	EbikeTravelRangeKm   *int32 `json:"ebike_travel_range_km,omitempty"`
	EbikeBatteryLevelPct *int16 `json:"ebike_battery_level_pct,omitempty"`
	EbikeAssistMode      *int16 `json:"ebike_assist_mode,omitempty"`
	EbikeAssistLevelPct  *int16 `json:"ebike_assist_level_pct,omitempty"`
	// FIT SDK — Health / Stress
	CoreTemperatureC        *float64 `json:"core_temperature_c,omitempty"`
	EnhancedRespirationRate *float64 `json:"enhanced_respiration_rate,omitempty"`
	CurrentStress           *float64 `json:"current_stress,omitempty"`
	BatterySocPct           *float64 `json:"battery_soc_pct,omitempty"`
	// FIT SDK — MTB Metrics
	Grit *float64 `json:"grit,omitempty"`
	Flow *float64 `json:"flow,omitempty"`
	// Garmin Stamina (undocumented record fields 137/138, 0-100%)
	PotentialStamina *int16 `json:"potential_stamina,omitempty"`
	Stamina          *int16 `json:"stamina,omitempty"`
	// Garmin GAP (undocumented record field 140, m/s)
	GapSpeedMS *float64 `json:"gap_speed_ms,omitempty"`
	// FIT SDK — Racket / Ball Sports
	StrokeType  *int16   `json:"stroke_type,omitempty"`
	Zone        *int16   `json:"zone,omitempty"`
	BallSpeedMs *float64 `json:"ball_speed_ms,omitempty"`
	// FIT SDK — Diving
	DepthM            *float64 `json:"depth_m,omitempty"`
	NextStopDepthM    *float64 `json:"next_stop_depth_m,omitempty"`
	NextStopTimeS     *int32   `json:"next_stop_time_s,omitempty"`
	TimeToSurfaceS    *int32   `json:"time_to_surface_s,omitempty"`
	NdlTimeS          *int32   `json:"ndl_time_s,omitempty"`
	CnsLoadPct        *int16   `json:"cns_load_pct,omitempty"`
	N2LoadPct         *int32   `json:"n2_load_pct,omitempty"`
	AirTimeRemainingS *int32   `json:"air_time_remaining_s,omitempty"`
	PressureSac       *float64 `json:"pressure_sac,omitempty"`
	VolumeSac         *float64 `json:"volume_sac,omitempty"`
	Rmv               *float64 `json:"rmv,omitempty"`
	Po2               *float64 `json:"po2,omitempty"`
	// FIT SDK — GPS Metadata
	Heading *float32 `json:"heading,omitempty"`
	// Phase 4b — Developer Field promotions
	RadarVehicleCount    *int16   `json:"radar_vehicle_count,omitempty"`
	RadarNearestRangeM   *int16   `json:"radar_nearest_range_m,omitempty"`
	RadarTotalCount      *int16   `json:"radar_total_count,omitempty"`
	RunningSmoothnessPct *float64 `json:"running_smoothness_pct,omitempty"`
	GlucoseMgDl          *float64 `json:"glucose_mg_dl,omitempty"`
	// FIT SDK — Developer Fields
	DeveloperFields map[string]any `json:"developer_fields,omitempty"`
	// DeveloperFieldsFormat mirrors StreamPoint.DeveloperFieldsFormat; it is
	// not part of the API response.
	DeveloperFieldsFormat int `json:"-"`
}

// EffectiveStreamSources says which per-point values the effective stream
// layer derives for one activity. It is plain data so bulk callers can load
// it once per run and pass it along.
type EffectiveStreamSources struct {
	ActivityID string
	StartedAt  time.Time
	EndedAt    *time.Time
	// DistanceSource is the effective distance source: "file", "gps" or
	// "group". A decision that does not apply (fallback, mirror not set)
	// is "file".
	DistanceSource string
	// DistanceAppliedM is the applied value of the distance decision (the
	// group target, and the reference of the gps stale test).
	DistanceAppliedM *float64
	// AlgorithmVersion is the algorithm version of the distance decision;
	// 0 without one.
	AlgorithmVersion int
	// ElevationDEM marks stored altitude rewritten from the elevation
	// model (activities.elevation_source = 'dem').
	ElevationDEM bool
	RecordingKind
	// MirrorStale marks a distance_source mirror that says computed while
	// no applicable distance decision backs it; the file distance applies.
	MirrorStale bool
	// PointCountHint is the expected number of stream rows (a slice
	// capacity hint); 0 when unknown.
	PointCountHint int
}

// DerivesDistance reports whether the distance (and with it the speed) is
// derived per point.
func (s EffectiveStreamSources) DerivesDistance() bool {
	return s.DistanceSource == "gps" || s.DistanceSource == "group"
}

// DerivesGrade reports whether the grade is derived per point: the distance
// is not the file value, or the altitude is from the elevation model.
func (s EffectiveStreamSources) DerivesGrade() bool {
	return s.DerivesDistance() || s.ElevationDEM
}

// Derives reports whether any per-point value is derived; otherwise the
// stored rows apply unchanged.
func (s EffectiveStreamSources) Derives() bool { return s.DerivesGrade() }

// WindowDegenerate reports a window that ends at or before its start; the
// effective loads then read the stream unwindowed.
func (s EffectiveStreamSources) WindowDegenerate() bool {
	return s.EndedAt != nil && !s.EndedAt.After(s.StartedAt)
}

// DerivedFields lists the stream fields the effective layer replaces or
// drops, in a stable order: distance, speed, grade and the device
// grade-adjusted speed when the distance is derived, plus the grade and the
// two device altitude-rate fields for elevation-model altitude (the device
// rates contradict that altitude); nil otherwise.
func (s EffectiveStreamSources) DerivedFields() []string {
	var f []string
	add := func(names ...string) {
		for _, n := range names {
			if !slices.Contains(f, n) {
				f = append(f, n)
			}
		}
	}
	if s.DerivesDistance() {
		add("distance_m", "speed_ms", "grade_pct", "gap_speed_ms")
	}
	if s.ElevationDEM {
		add("grade_pct", "vertical_speed_ms", "ascent_rate_ms")
	}
	return f
}
