package model

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Activity is the DB/API representation of an activity.
type Activity struct {
	ID                string              `json:"id"`
	UserID            string              `json:"user_id"`
	FileHash          *string             `json:"file_hash,omitempty"`
	ImportPendingHash *string             `json:"-"`
	Title             *string             `json:"title"`
	DisplayTitle      *string             `json:"display_title,omitempty"`
	TitleAuto         *string             `json:"title_auto,omitempty"`
	Description       *string             `json:"description,omitempty"`
	SportType         string              `json:"sport_type"`
	SubType           *string             `json:"sub_type,omitempty"`
	FitSportID        *int16              `json:"fit_sport_id,omitempty"`
	FitSubSportID     *int16              `json:"fit_sub_sport_id,omitempty"`
	IsElectric        bool                `json:"is_electric"`
	IsVirtual         bool                `json:"is_virtual"`
	IsCommute         bool                `json:"is_commute"`
	Counting          Counting            `json:"counting,omitempty"`
	CountingInherited map[string][]string `json:"counting_inherited,omitempty"`

	IsManualEntry     bool       `json:"is_manual_entry"`
	SportTypeIsManual bool       `json:"sport_type_is_manual,omitempty"`
	ParsedSportType   *string    `json:"-"` // the sport as imported, before rules and edits
	ParsedSubType     *string    `json:"-"`
	StartedAt         time.Time  `json:"started_at"`
	EndedAt           *time.Time `json:"ended_at,omitempty"`
	ElapsedTimeS      *int       `json:"elapsed_time_s,omitempty"`
	TimerTimeS        *int       `json:"timer_time_s,omitempty"`
	MovingTimeS       *int       `json:"moving_time_s,omitempty"`
	DistanceM         *float64   `json:"distance_m,omitempty"`
	ElevationGainM    *float64   `json:"elevation_gain_m,omitempty"`
	ElevationLossM    *float64   `json:"elevation_loss_m,omitempty"`
	MaxElevationM     *float64   `json:"max_elevation_m,omitempty"`
	MinElevationM     *float64   `json:"min_elevation_m,omitempty"`
	AvgSpeedMS        *float64   `json:"avg_speed_ms,omitempty"`
	MaxSpeedMS        *float64   `json:"max_speed_ms,omitempty"`
	AvgHeartRate      *float64   `json:"avg_heart_rate,omitempty"`
	MaxHeartRate      *int       `json:"max_heart_rate,omitempty"`
	AvgPowerW         *float64   `json:"avg_power_w,omitempty"`
	MaxPowerW         *int       `json:"max_power_w,omitempty"`
	NormalizedPowerW  *float64   `json:"normalized_power_w,omitempty"`
	AvgCadence        *float64   `json:"avg_cadence,omitempty"`
	MaxCadence        *int       `json:"max_cadence,omitempty"`
	AvgTemperatureC   *float64   `json:"avg_temperature_c,omitempty"`
	MinTemperatureC   *float64   `json:"min_temperature_c,omitempty"`
	MaxTemperatureC   *float64   `json:"max_temperature_c,omitempty"`
	TSS               *float64   `json:"tss,omitempty"`
	TRIMP             *float64   `json:"trimp,omitempty"`
	// Set in lists, for an activity with legs.
	CountedTotals *CountedTotals `json:"counted_totals,omitempty"`
	// Self-computed metrics (canonical values for PMC pipeline)
	ComputedTSS    *float64 `json:"computed_tss,omitempty"`
	ComputedNPW    *float64 `json:"computed_np_w,omitempty"`
	ComputedNGPMps *float64 `json:"computed_ngp_mps,omitempty"`
	TSSMethod      *string  `json:"tss_method,omitempty"`
	ComputedIF     *float64 `json:"computed_if,omitempty"`
	// Set in the detail while a new computed load is due: the one above is the
	// previous one until then.
	LoadRecomputePending    bool                     `json:"load_recompute_pending,omitempty"`
	MinHeartRate            *int                     `json:"min_heart_rate,omitempty"`
	TotalCalories           *int                     `json:"total_calories,omitempty"`
	AerobicTrainingEffect   *float64                 `json:"aerobic_training_effect,omitempty"`
	AnaerobicTrainingEffect *float64                 `json:"anaerobic_training_effect,omitempty"`
	TrainingLoadPeak        *float64                 `json:"training_load_peak,omitempty"`
	AvgSpo2Pct              *int                     `json:"avg_spo2_pct,omitempty"`
	AvgRespirationRate      *float64                 `json:"avg_respiration_rate,omitempty"`
	AvgStressLevel          *int                     `json:"avg_stress_level,omitempty"`
	WorkoutRpe              *int                     `json:"workout_rpe,omitempty"`
	WorkoutFeel             *int                     `json:"workout_feel,omitempty"`
	SessionRmssdMs          *int                     `json:"session_rmssd_ms,omitempty"`
	AvgCoreTemperatureC     *float64                 `json:"avg_core_temperature_c,omitempty"`
	ThresholdPowerW         *int                     `json:"threshold_power_w,omitempty"`
	VariabilityIndex        *float64                 `json:"variability_index,omitempty"`
	EfficiencyFactor        *float64                 `json:"efficiency_factor,omitempty"`
	AerobicDecoupling       *float64                 `json:"aerobic_decoupling,omitempty"`
	GearID                  *string                  `json:"gear_id,omitempty"`
	IsIndoor                bool                     `json:"is_indoor"`
	Tags                    []string                 `json:"tags"`
	Visibility              string                   `json:"visibility"`
	HideMap                 bool                     `json:"hide_map"`
	DataVisibility          map[string]any           `json:"data_visibility,omitempty"`
	Source                  *string                  `json:"source,omitempty"`
	SourceDevice            *string                  `json:"source_device,omitempty"`
	EnrichmentStatus        string                   `json:"enrichment_status"`
	NeedsClassification     bool                     `json:"needs_classification"`
	HasGPS                  bool                     `json:"has_gps"`
	StartCity               *string                  `json:"start_city,omitempty"`
	EndCity                 *string                  `json:"end_city,omitempty"`
	StartState              *string                  `json:"start_state,omitempty"`
	StartCountry            *string                  `json:"start_country,omitempty"`
	StartCountryCode        *string                  `json:"start_country_code,omitempty"`
	EndCountry              *string                  `json:"end_country,omitempty"`
	EndCountryCode          *string                  `json:"end_country_code,omitempty"`
	LocationCountry         *string                  `json:"location_country,omitempty"`
	LocationCountryCode     *string                  `json:"location_country_code,omitempty"`
	VisitedCountryCodes     []string                 `json:"visited_country_codes,omitempty"`
	WeatherReadings         []WeatherReading         `json:"weather_readings,omitempty"`
	GearAssignments         []ActivityGearAssignment `json:"gear_assignments,omitempty"`
	IsRoundTrip             bool                     `json:"is_round_trip"`
	Intensity               *string                  `json:"intensity,omitempty"`
	TimeOfDay               []string                 `json:"time_of_day,omitempty"`
	SunriseAt               *time.Time               `json:"sunrise_at,omitempty"`
	SunsetAt                *time.Time               `json:"sunset_at,omitempty"`
	OriginalFilename        *string                  `json:"original_filename,omitempty"`
	OriginalFileFormat      *string                  `json:"original_file_format,omitempty"`
	CreatedAt               time.Time                `json:"created_at"`
	UpdatedAt               time.Time                `json:"updated_at"`
	// Manually assigned location from a location tag (independent of GPS start_lat/start_lng).
	LocationLat *float64 `json:"location_lat,omitempty"`
	LocationLng *float64 `json:"location_lng,omitempty"`
	// start_lat/start_lon = GPS start point (auto-detected from track)
	// Not to be confused with location_lat/location_lng which is the manually assigned location tag.
	StartLat *float64 `json:"start_lat,omitempty"`
	StartLon *float64 `json:"start_lon,omitempty"`
	EndLat   *float64 `json:"end_lat,omitempty"`
	EndLon   *float64 `json:"end_lon,omitempty"`
	// Lift statistics (aggregated from confirmed lift candidates).
	LiftCount              *int     `json:"lift_count,omitempty"`
	LiftDistanceM          *float64 `json:"lift_distance_m,omitempty"`
	LiftAscentM            *float64 `json:"lift_ascent_m,omitempty"`
	LiftDescentM           *float64 `json:"lift_descent_m,omitempty"`
	LiftDurationS          *int     `json:"lift_duration_s,omitempty"`
	ExcludeLiftSubtraction bool     `json:"exclude_lift_subtraction"`
	// LiftsAcknowledgedAt is set when the user has reviewed lift candidates
	// (confirm-all/reject-all/single-action via review modal, or X-close
	// = acknowledge). NULL means the modal should show on next visit.
	// Phase 4d migration 000358.
	LiftsAcknowledgedAt *time.Time `json:"lifts_acknowledged_at,omitempty"`
	// LiftDetectionOSMOverride overrides the user-level enable_lift_detection_osm
	// setting for this activity. NULL means use the user setting.
	// Migration 000358.
	LiftDetectionOSMOverride *bool `json:"lift_detection_osm_override,omitempty"`
	// LiftDetectionHeuristicOverride overrides the user-level
	// enable_lift_detection_heuristic setting for this activity.
	// NULL means use the user setting. Migration 000358.
	LiftDetectionHeuristicOverride *bool  `json:"lift_detection_heuristic_override,omitempty"`
	ElevationSource                string `json:"elevation_source,omitempty" db:"elevation_source"`
	DistanceSource                 string `json:"distance_source,omitempty" db:"distance_source"`
	// Multisport parent/child
	ParentID   *string `json:"parent_id,omitempty"`
	ChildCount int     `json:"child_count,omitempty"` // Computed, not in DB
	// Recording group: true if this activity is a secondary (non-primary) member of a recording group.
	IsGroupSecondary bool `json:"is_group_secondary"`
	// RecordingGroupID is the ID of the recording group this activity belongs to, if any.
	RecordingGroupID *string `json:"recording_group_id,omitempty"`
	// Platform IDs for deep-linking back to the source platform.
	GarminActivityID *int64 `json:"garmin_activity_id,omitempty"`
	StravaActivityID *int64 `json:"strava_activity_id,omitempty"`
	KomootTourID     *int64 `json:"komoot_tour_id,omitempty"`
	// Sport conflict resolution
	SportConflictPending bool               `json:"sport_conflict_pending"`
	SportConflictMeta    *SportConflictMeta `json:"sport_conflict,omitempty"`
	// Device registry link
	RecordingDeviceID   *string `json:"recording_device_id,omitempty"`
	RecordingDeviceName *string `json:"recording_device_name,omitempty"`
	// Sidecar / manual-title tracking
	TitleIsManual bool `json:"title_is_manual,omitempty"`
	// ManualFields names the columns whose value the user set by hand.
	ManualFields []string `json:"-"`

	// Unified FileStore — link to user_files registry entry for the original file.
	FileID *string `json:"file_id,omitempty"`

	// NumSessions is the number of FIT sessions. Values > 1 indicate a multi-sport activity.
	NumSessions *int `json:"num_sessions,omitempty"`

	// Timezone is the IANA timezone string (e.g. "America/Los_Angeles") determined
	// from the GPS start position. NULL for indoor/virtual activities without GPS.
	Timezone *string `json:"timezone,omitempty"`

	// FIT SDK — Workout FK
	WorkoutID *string `json:"workout_id,omitempty"`

	// FIT SDK — Movement / Cycles
	TotalCycles       *int32   `json:"total_cycles,omitempty"`
	TotalWorkJ        *int32   `json:"total_work_j,omitempty"`
	TotalFatCalories  *int32   `json:"total_fat_calories,omitempty"`
	MetabolicCalories *int32   `json:"metabolic_calories,omitempty"`
	TotalMovingTimeS  *float64 `json:"total_moving_time_s,omitempty"`

	// FIT SDK — Swimming
	SwimStroke         *string  `json:"swim_stroke,omitempty"`
	PoolLengthM        *float64 `json:"pool_length_m,omitempty"`
	PoolLengthUnit     *string  `json:"pool_length_unit,omitempty"`
	NumLengths         *int32   `json:"num_lengths,omitempty"`
	NumActiveLengths   *int32   `json:"num_active_lengths,omitempty"`
	AvgStrokeCount     *float64 `json:"avg_stroke_count,omitempty"`
	AvgStrokeDistanceM *float64 `json:"avg_stroke_distance_m,omitempty"`
	StrokeCount        []int32  `json:"stroke_count,omitempty"`
	ZoneCount          []int32  `json:"zone_count,omitempty"`

	// FIT SDK — Cadence Extended
	AvgFractionalCadence  *float64 `json:"avg_fractional_cadence,omitempty"`
	MaxFractionalCadence  *float64 `json:"max_fractional_cadence,omitempty"`
	TotalFractionalCycles *float64 `json:"total_fractional_cycles,omitempty"`

	// FIT SDK — Running Dynamics
	AvgVerticalOscillationMm *float64 `json:"avg_vertical_oscillation_mm,omitempty"`
	AvgStanceTimeMs          *float64 `json:"avg_stance_time_ms,omitempty"`
	AvgStanceTimePct         *float64 `json:"avg_stance_time_pct,omitempty"`
	AvgStanceTimeBalancePct  *float64 `json:"avg_stance_time_balance_pct,omitempty"`
	AvgStepLengthMm          *float64 `json:"avg_step_length_mm,omitempty"`
	AvgVerticalRatioPct      *float64 `json:"avg_vertical_ratio_pct,omitempty"`

	// FIT SDK — Grade
	AvgGradePct    *float64 `json:"avg_grade_pct,omitempty"`
	AvgPosGradePct *float64 `json:"avg_pos_grade_pct,omitempty"`
	AvgNegGradePct *float64 `json:"avg_neg_grade_pct,omitempty"`
	MaxPosGradePct *float64 `json:"max_pos_grade_pct,omitempty"`
	MaxNegGradePct *float64 `json:"max_neg_grade_pct,omitempty"`

	// FIT SDK — Vertical Speed
	AvgPosVerticalSpeedMs *float64 `json:"avg_pos_vertical_speed_ms,omitempty"`
	AvgNegVerticalSpeedMs *float64 `json:"avg_neg_vertical_speed_ms,omitempty"`
	MaxPosVerticalSpeedMs *float64 `json:"max_pos_vertical_speed_ms,omitempty"`
	MaxNegVerticalSpeedMs *float64 `json:"max_neg_vertical_speed_ms,omitempty"`
	AvgVamMs              *float64 `json:"avg_vam_ms,omitempty"`

	// FIT SDK — Altitude Extended
	AvgAltitudeM            *float64 `json:"avg_altitude_m,omitempty"`
	TotalFractionalAscentM  *float64 `json:"total_fractional_ascent_m,omitempty"`
	TotalFractionalDescentM *float64 `json:"total_fractional_descent_m,omitempty"`

	// FIT SDK — Pedal Analytics (15)
	AvgLeftTorqueEffectivenessPct  *float64 `json:"avg_left_torque_effectiveness_pct,omitempty"`
	AvgRightTorqueEffectivenessPct *float64 `json:"avg_right_torque_effectiveness_pct,omitempty"`
	AvgLeftPedalSmoothnessPct      *float64 `json:"avg_left_pedal_smoothness_pct,omitempty"`
	AvgRightPedalSmoothnessPct     *float64 `json:"avg_right_pedal_smoothness_pct,omitempty"`
	AvgCombinedPedalSmoothnessPct  *float64 `json:"avg_combined_pedal_smoothness_pct,omitempty"`
	AvgLeftPcoMm                   *int16   `json:"avg_left_pco_mm,omitempty"`
	AvgRightPcoMm                  *int16   `json:"avg_right_pco_mm,omitempty"`
	AvgLeftPowerPhaseStartDeg      *float64 `json:"avg_left_power_phase_start_deg,omitempty"`
	AvgLeftPowerPhaseEndDeg        *float64 `json:"avg_left_power_phase_end_deg,omitempty"`
	AvgLeftPowerPhasePeakStartDeg  *float64 `json:"avg_left_power_phase_peak_start_deg,omitempty"`
	AvgLeftPowerPhasePeakEndDeg    *float64 `json:"avg_left_power_phase_peak_end_deg,omitempty"`
	AvgRightPowerPhaseStartDeg     *float64 `json:"avg_right_power_phase_start_deg,omitempty"`
	AvgRightPowerPhaseEndDeg       *float64 `json:"avg_right_power_phase_end_deg,omitempty"`
	AvgRightPowerPhasePeakStartDeg *float64 `json:"avg_right_power_phase_peak_start_deg,omitempty"`
	AvgRightPowerPhasePeakEndDeg   *float64 `json:"avg_right_power_phase_peak_end_deg,omitempty"`

	// FIT SDK — Power/Cadence by Position
	AvgPowerPositionW  []int32 `json:"avg_power_position_w,omitempty"`
	MaxPowerPositionW  []int32 `json:"max_power_position_w,omitempty"`
	AvgCadencePosition []int16 `json:"avg_cadence_position,omitempty"`
	MaxCadencePosition []int16 `json:"max_cadence_position,omitempty"`

	// FIT SDK — Standing/Sitting
	TimeStandingS *float64 `json:"time_standing_s,omitempty"`
	StandCount    *int32   `json:"stand_count,omitempty"`

	// FIT SDK — E-Bike
	AvgLevMotorPowerW        *int32   `json:"avg_lev_motor_power_w,omitempty"`
	MaxLevMotorPowerW        *int32   `json:"max_lev_motor_power_w,omitempty"`
	LevBatteryConsumptionPct *float64 `json:"lev_battery_consumption_pct,omitempty"`

	// FIT SDK — MTB Grit/Flow
	TotalGrit *float64 `json:"total_grit,omitempty"`
	TotalFlow *float64 `json:"total_flow,omitempty"`
	AvgGrit   *float64 `json:"avg_grit,omitempty"`
	AvgFlow   *float64 `json:"avg_flow,omitempty"`

	// FIT SDK — Jumps
	JumpCount *int32 `json:"jump_count,omitempty"`

	// FIT SDK — Ball Sports
	MaxBallSpeedMs *float64 `json:"max_ball_speed_ms,omitempty"`
	AvgBallSpeedMs *float64 `json:"avg_ball_speed_ms,omitempty"`
	PlayerScore    *int32   `json:"player_score,omitempty"`
	OpponentScore  *int32   `json:"opponent_score,omitempty"`
	OpponentName   *string  `json:"opponent_name,omitempty"`

	// FIT SDK — Hemoglobin (arrays for multi-sensor)
	AvgTotalHemoglobinConc    []float64 `json:"avg_total_hemoglobin_conc,omitempty"`
	MinTotalHemoglobinConc    []float64 `json:"min_total_hemoglobin_conc,omitempty"`
	MaxTotalHemoglobinConc    []float64 `json:"max_total_hemoglobin_conc,omitempty"`
	AvgSaturatedHemoglobinPct []float64 `json:"avg_saturated_hemoglobin_pct,omitempty"`
	MinSaturatedHemoglobinPct []float64 `json:"min_saturated_hemoglobin_pct,omitempty"`
	MaxSaturatedHemoglobinPct []float64 `json:"max_saturated_hemoglobin_pct,omitempty"`

	// FIT SDK — Diving
	AvgDepthM        *float64 `json:"avg_depth_m,omitempty"`
	MaxDepthM        *float64 `json:"max_depth_m,omitempty"`
	SurfaceIntervalS *int32   `json:"surface_interval_s,omitempty"`
	DiveNumber       *int32   `json:"dive_number,omitempty"`
	StartCnsPct      *int16   `json:"start_cns_pct,omitempty"`
	EndCnsPct        *int16   `json:"end_cns_pct,omitempty"`
	StartN2Pct       *int32   `json:"start_n2_pct,omitempty"`
	EndN2Pct         *int32   `json:"end_n2_pct,omitempty"`
	O2ToxicityOtu    *int32   `json:"o2_toxicity_otu,omitempty"`

	// FIT SDK — Respiration / HRV Extended
	MaxRespirationRate *float64 `json:"max_respiration_rate,omitempty"`
	MinRespirationRate *float64 `json:"min_respiration_rate,omitempty"`
	SdrrHrvMs          *int16   `json:"sdrr_hrv_ms,omitempty"`

	// FIT SDK — Temperature Extended
	MinCoreTemperatureC *float64 `json:"min_core_temperature_c,omitempty"`
	MaxCoreTemperatureC *float64 `json:"max_core_temperature_c,omitempty"`

	// FIT SDK — Misc
	AvgLapTimeS      *float64 `json:"avg_lap_time_s,omitempty"`
	BestLapIndex     *int16   `json:"best_lap_index,omitempty"`
	NumLaps          *int32   `json:"num_laps,omitempty"`
	FirstLapIndex    *int32   `json:"first_lap_index,omitempty"`
	IntensityFactor  *float64 `json:"intensity_factor,omitempty"`
	LeftRightBalance *float64 `json:"left_right_balance,omitempty"`
	SportProfileName *string  `json:"sport_profile_name,omitempty"`
	SportIndex       *int16   `json:"sport_index,omitempty"`
	NecLat           *float64 `json:"nec_lat,omitempty"`
	NecLng           *float64 `json:"nec_lng,omitempty"`
	SwcLat           *float64 `json:"swc_lat,omitempty"`
	SwcLng           *float64 `json:"swc_lng,omitempty"`

	// FIT SDK — VO2max (from max_met_data message)
	Vo2MaxMlKgMin     *float64 `json:"vo2max_ml_kg_min,omitempty"`
	Vo2MaxCalibrated  *bool    `json:"vo2max_calibrated,omitempty"`
	Vo2MaxHrSource    *string  `json:"vo2max_hr_source,omitempty"`
	Vo2MaxSpeedSource *string  `json:"vo2max_speed_source,omitempty"`

	// FIT SDK — GPS Metadata / Session GPS quality
	GpsAccuracyM *int `json:"gps_accuracy_m,omitempty"`

	// Suunto — Training Load Metrics (from developer fields)
	SuuntoVO2max        *float64 `json:"suunto_vo2max,omitempty"`
	SuuntoPeakEPOC      *float64 `json:"suunto_peak_epoc,omitempty"`
	SuuntoRecoveryTimeH *float64 `json:"suunto_recovery_time_h,omitempty"`

	// Track geometry metadata (populated from activity_tracks on detail fetch).
	TrackPointCount  int  `json:"track_point_count,omitempty"`
	HasHighRateTrack bool `json:"has_high_rate_track,omitempty"`

	// Running Form — computed from stream (GCT, VO, stance balance, cadence).
	RunningFormDutyFactor    *float64 `json:"running_form_duty_factor,omitempty"`
	RunningFormVerticalRatio *float64 `json:"running_form_vertical_ratio,omitempty"`
	RunningFormGCTAsymmetry  *float64 `json:"running_form_gct_asymmetry_pct,omitempty"`
	RunningFormFatigueDuty   *float64 `json:"running_form_fatigue_duty,omitempty"`
	RunningFormFatigueVR     *float64 `json:"running_form_fatigue_vr,omitempty"`
	RunningFormTier          *int     `json:"running_form_tier,omitempty"`

	// Fusion Consistency — Phase 2 Dual-Read fields.
	// FusionMemberships lists the source activities and field keys for a merged activity.
	// Populated from activity_fusion_memberships; elided when empty (non-merged activities).
	FusionMemberships []FusionMembershipResponse `json:"fusion_memberships,omitempty"`
	// FusionSourceCount is how many distinct merged activities reference this activity as a source.
	// Drives the Cross-Fusion badge. Elided when 0 (non-source activities).
	FusionSourceCount int `json:"fusion_source_count,omitempty"`

	// GroupTags are the tags of the other recordings of the same outing that this
	// one lacks. Only GET and PATCH of a single activity return them, as an array
	// that can be empty; nil means not read.
	GroupTags []GroupTag `json:"group_tags,omitzero"`
	// LiftMovingTimeS is the part of the moving time spent in lifts that count.
	// Only GET and PATCH of a single activity return it, for an activity with lifts.
	LiftMovingTimeS *int `json:"lift_moving_time_s,omitempty"`
}

// SameSport compares the sport and the modifiers used by activity refreshes.
func (a *Activity) SameSport(b *Activity) bool {
	return a.SportType == b.SportType &&
		(a.SubType == b.SubType || (a.SubType != nil && b.SubType != nil && *a.SubType == *b.SubType)) &&
		a.IsIndoor == b.IsIndoor && a.IsVirtual == b.IsVirtual && a.IsElectric == b.IsElectric
}

// MovingThreshold returns the speed at which this recording counts as moving.
func (a *Activity) MovingThreshold() float64 {
	sub := ""
	if a.SubType != nil {
		sub = *a.SubType
	}
	return sport.MovingThresholdForTuple(a.SportType, sub)
}

// CanRestoreStandalone excludes recordings that need session context or
// belong to an unfinished import, even when the file hash matches.
func (a *Activity) CanRestoreStandalone() bool {
	return a.ParentID == nil && a.SportType != "multisport" && a.ImportPendingHash == nil
}

// GroupTag is a tag that another recording of the same outing has.
type GroupTag struct {
	TagID string `json:"tag_id"`
	Name  string `json:"name"`
	// ActivityID is the recording with the tag.
	ActivityID string `json:"activity_id"`
	// Source is part for a leg of the activity itself, and recording for another
	// device of its recording group or a leg of that.
	Source string `json:"source"`
}

// FusionMembershipResponse is the API-facing projection of a fusion membership row.
// MergedID and UserID are elided: clients infer MergedID from the enclosing activity's
// id, and UserID is always the caller's own.
type FusionMembershipResponse struct {
	SourceID string `json:"source_id"`
	FieldKey string `json:"field_key"`
}

// SportConflictMeta holds conflict metadata embedded from import_queue.
type SportConflictMeta struct {
	FileSport          string `json:"file_sport"`
	FileSubType        string `json:"file_sub_type,omitempty"`
	FileIsElectric     bool   `json:"file_is_electric,omitempty"`
	FileIsIndoor       bool   `json:"file_is_indoor,omitempty"`
	FileIsVirtual      bool   `json:"file_is_virtual,omitempty"`
	FileSource         string `json:"file_source"`
	PlatformSport      string `json:"platform_sport"`
	PlatformSubType    string `json:"platform_sub_type,omitempty"`
	PlatformIsElectric bool   `json:"platform_is_electric,omitempty"`
	PlatformIsIndoor   bool   `json:"platform_is_indoor,omitempty"`
	PlatformIsVirtual  bool   `json:"platform_is_virtual,omitempty"`
	PlatformSource     string `json:"platform_source"`
	// Corrected is set if the activity has the platform sport until the user
	// answers. Without it, a manual sport next to the question is the user's.
	Corrected bool `json:"-"`
}

// ParseSportConflictMeta reads the stored metadata of a sport question. It
// returns nil if the metadata is malformed or names no sport for the file.
func ParseSportConflictMeta(raw []byte) *SportConflictMeta {
	var stored struct {
		SportConflictMeta
		Corrected bool `json:"corrected"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.FileSport == "" {
		return nil
	}
	stored.SportConflictMeta.Corrected = stored.Corrected
	return &stored.SportConflictMeta
}

// ActivityUpdate is the PATCH request body for updating an activity.
type ActivityUpdate struct {
	Title            *string         `json:"title,omitempty"`
	ClearTitle       *bool           `json:"clear_title,omitempty"`
	Description      *string         `json:"description,omitempty"`
	ClearDescription *bool           `json:"clear_description,omitempty"`
	SportType        *string         `json:"sport_type,omitempty"`
	SubType          *string         `json:"sub_type,omitempty"`
	IsIndoor         *bool           `json:"is_indoor,omitempty"`
	IsElectric       *bool           `json:"is_electric,omitempty"`
	IsVirtual        *bool           `json:"is_virtual,omitempty"`
	Tags             []string        `json:"tags,omitempty"`
	Visibility       *string         `json:"visibility,omitempty"`
	HideMap          *bool           `json:"hide_map,omitempty"`
	DataVisibility   map[string]any  `json:"data_visibility,omitempty"`
	GearID           json.RawMessage `json:"gear_id,omitempty"`
	// Manually assigned location (independent of GPS start_lat/start_lng).
	LocationLat            *float64 `json:"location_lat,omitempty"`
	LocationLng            *float64 `json:"location_lng,omitempty"`
	ExcludeLiftSubtraction *bool    `json:"exclude_lift_subtraction,omitempty"`
	WorkoutFeel            *int     `json:"workout_feel,omitempty"`
	ClearWorkoutFeel       *bool    `json:"clear_workout_feel,omitempty"`
	WorkoutRpe             *int     `json:"workout_rpe,omitempty"`
	ClearWorkoutRpe        *bool    `json:"clear_workout_rpe,omitempty"`
	Counting               Counting `json:"counting,omitempty"`
}

// CountedTotals has the values of the legs of a multisport activity that count in
// statistics, lifts included. They differ from its own if a leg is left out.
type CountedTotals struct {
	// Count is 1, or 0 if no leg counts.
	Count          int      `json:"count"`
	DistanceM      *float64 `json:"distance_m,omitempty"`
	ElapsedTimeS   *int     `json:"elapsed_time_s,omitempty"`
	MovingTimeS    *int     `json:"moving_time_s,omitempty"`
	ElevationGainM *float64 `json:"elevation_gain_m,omitempty"`
}

// ActivityList is the paginated list response.
type ActivityList struct {
	Activities []Activity `json:"activities"`
	NextCursor string     `json:"next_cursor,omitempty"`
	Total      int        `json:"total"`
	// ValueReviewOpenAuto is set with the value_review=open filter on the
	// first page (no cursor) only: the number of the user's activities (hidden parts counted on their
	// own) with an open automatic or device-rule correction, the items the
	// bulk action acknowledge confirms. Account-wide, like that action.
	ValueReviewOpenAuto *int64 `json:"value_review_open_auto,omitempty"`
}

// ActivityFilters holds filter parameters for the ListActivities query.
type ActivityFilters struct {
	SportPredicates []sport.Predicate
	SportTypes      []string
	SubTypes        []string
	DateFrom        string
	DateTo          string
	IsIndoor        *bool
	IsElectric      *bool
	IsVirtual       *bool
	IsCommute       *bool
	HasGPS          *bool
	HasLocation     *bool
	GearID          *uuid.UUID
	Search          string
	LiftReview      string
	ValueReview     string // "open": activities, or hidden parts of them, with an open value review
	IncludeTags     []uuid.UUID
	ExcludeTags     []uuid.UUID
	IncludeGear     []uuid.UUID
	ExcludeGear     []uuid.UUID
	IncludeDevices  []uuid.UUID
	ExcludeDevices  []uuid.UUID
	CountryCodes    []string
}

// UploadResponse wraps the activity with optional warnings.
type UploadResponse struct {
	Activity *Activity `json:"activity"`
	Warnings []string  `json:"warnings,omitempty"`
}

// PMCDay contains mixed temporal semantics (Banister convention):
//
// Calculation order per day:
//  1. TSB = CTL_previous - ATL_previous  (readiness AT START of today)
//  2. CTL = update with today's TSS       (fitness AFTER today's training)
//  3. ATL = update with today's TSS       (fatigue AFTER today's training)
//
// This is intentional: TSB describes readiness before today's load, while CTL
// and ATL describe fitness/fatigue after today's load.
type PMCDay struct {
	UserID     string  `json:"-"`
	Date       string  `json:"date"`
	TSS        float64 `json:"tss"`
	CTL        float64 `json:"ctl"`
	ATL        float64 `json:"atl"`
	TSB        float64 `json:"tsb"`
	ACWR       float64 `json:"acwr"`                  // EWMA ATL/CTL — computed on read in database/pmc.go
	ACWRRA     float64 `json:"acwr_ra"`               // Rolling Average 7:28 uncoupled — computed during recompute
	SportGroup string  `json:"sport_group,omitempty"` // empty = "__combined__" (legacy), sport-specific rows use e.g. "cycling"
}

// ProblemDetail is an RFC 7807 error response, optionally extended with a
// machine-readable code field (RFC 9457 §3.1.4 style) for callers that need
// to distinguish multiple causes within the same status code without
// string-matching the detail text. Existing WriteError callers leave Code
// empty so the body stays a backwards-compatible RFC 7807 shape via omitempty.
type ProblemDetail struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Code     string `json:"code,omitempty"`
	Instance string `json:"instance,omitempty"`
	// JobID is an optional RFC 9457 §3.2 extension member: when a 409 rejects
	// the request because a background job is already running for the same
	// resource, the caller can subscribe to /api/jobs/<JobID> for progress
	// without parsing Detail. Empty → omitted.
	JobID string `json:"job_id,omitempty"`
	// RetryAfter repeats the Retry-After header in seconds, for clients that
	// see only the body of a failed request, such as the map library.
	RetryAfter int `json:"retry_after,omitempty"`
	// UpstreamStatus is the HTTP status another server answered with, when
	// that is why the request failed.
	UpstreamStatus int `json:"upstream_status,omitempty"`
}

// ActivityWithPath is a lightweight struct used for shadow FS rename operations.
type ActivityWithPath struct {
	ID                 string    `json:"id"`
	StartedAt          time.Time `json:"started_at"`
	SportType          string    `json:"sport_type"`
	SubType            *string   `json:"sub_type,omitempty"`
	Title              *string   `json:"title,omitempty"`
	City               *string   `json:"city,omitempty"`
	DistanceM          *float64  `json:"distance_m,omitempty"`
	ElapsedTimeS       *int      `json:"elapsed_time_s,omitempty"`
	OriginalFileFormat *string   `json:"original_file_format,omitempty"`
}

// PrivacyZone represents a user-defined private zone (e.g. home, work).
type PrivacyZone struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	Name      string    `json:"name"`
	Lat       float64   `json:"lat"`
	Lng       float64   `json:"lng"`
	RadiusM   int       `json:"radius_m"`
	Color     string    `json:"color"`
	IsActive  bool      `json:"is_active"`
	CreatedAt time.Time `json:"created_at"`
	// Polygon fields (zone_type = 'polygon')
	ZoneType string  `json:"zone_type"`         // 'circle' or 'polygon'
	Polygon  *string `json:"polygon,omitempty"` // GeoJSON Polygon string, set when zone_type='polygon'
}

// PrivacyZoneUpdate is the request body for updating a private zone.
type PrivacyZoneUpdate struct {
	Name     *string  `json:"name,omitempty"`
	Lat      *float64 `json:"lat,omitempty"`
	Lng      *float64 `json:"lng,omitempty"`
	RadiusM  *int     `json:"radius_m,omitempty"`
	Color    *string  `json:"color,omitempty"`
	IsActive *bool    `json:"is_active,omitempty"`
	// Polygon fields
	ZoneType *string `json:"zone_type,omitempty"` // 'circle' or 'polygon'
	Polygon  *string `json:"polygon,omitempty"`   // GeoJSON Polygon string
}

// GeoTag represents a geographic feature associated with an activity.
type GeoTag struct {
	ID           string    `json:"id"`
	ActivityID   string    `json:"activity_id"`
	Category     string    `json:"category"`
	Name         string    `json:"name"`
	OsmType      *string   `json:"osm_type,omitempty"` // "N", "W" or "R"; with OsmID the OSM identity
	OsmID        *int64    `json:"osm_id,omitempty"`
	Lat          *float64  `json:"lat,omitempty"`
	Lng          *float64  `json:"lng,omitempty"`
	Ele          *float64  `json:"ele,omitempty"`
	DistM        *float64  `json:"dist_m,omitempty"`
	DurationMin  *int      `json:"duration_min,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	MapType      *string   `json:"map_type,omitempty"       db:"map_type"`
	MapPointLat  *float64  `json:"map_point_lat,omitempty"  db:"map_point_lat"`
	MapPointLon  *float64  `json:"map_point_lon,omitempty"  db:"map_point_lon"`
	MapBboxWest  *float64  `json:"map_bbox_west,omitempty"  db:"map_bbox_west"`
	MapBboxSouth *float64  `json:"map_bbox_south,omitempty" db:"map_bbox_south"`
	MapBboxEast  *float64  `json:"map_bbox_east,omitempty"  db:"map_bbox_east"`
	MapBboxNorth *float64  `json:"map_bbox_north,omitempty" db:"map_bbox_north"`
	LengthM      *float64  `json:"length_m,omitempty"       db:"length_m"`
	EleM         *float64  `json:"ele_m,omitempty"          db:"ele_m"`
	// MapSection is a geometry column — read from DB as GeoJSON via ST_AsGeoJSON.
	MapSection *string `json:"map_section,omitempty" db:"-"`
	Source     *string `json:"source,omitempty"`
	AdminLevel *int16  `json:"admin_level,omitempty" db:"admin_level"`
}

// Tag represents a user-defined tag for categorizing activities.
type Tag struct {
	ID              string          `json:"id"`
	UserID          string          `json:"user_id"`
	Name            string          `json:"name"`
	Color           string          `json:"color"`
	TextColor       string          `json:"text_color"`
	Category        string          `json:"category"`
	IsSystem        bool            `json:"is_system"`
	SystemCode      *string         `json:"system_code,omitempty"`
	IsAuto          bool            `json:"is_auto"`
	Conditions      json.RawMessage `json:"conditions,omitempty"`
	ConditionGroups json.RawMessage `json:"condition_groups,omitempty"`
	ConditionsLogic *string         `json:"conditions_logic,omitempty"`
	Description     *string         `json:"description,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	// Optional geo-coordinates — when set, the tag acts as a "location tag"
	// that appears as a pin on the map.
	Lat           *float64 `json:"lat,omitempty"`
	Lng           *float64 `json:"lng,omitempty"`
	Zone          *TagZone `json:"zone,omitempty"`
	HasAutomation bool     `json:"has_automation"`
	CoverFileID   *string  `json:"cover_file_id,omitempty"`
}

// CountedTag is a tag with the number of activities that have it. The number is
// calculated, so loading or writing a tag does not provide it.
type CountedTag struct {
	Tag
	ActivityCount int `json:"activity_count"`
}

// TagZone represents an optional geographic zone attached to a location tag.
// zone_type is "circle" (center + radius_m) or "polygon" (polygon GeoJSON).
type TagZone struct {
	ID        string      `json:"id"`
	TagID     string      `json:"tag_id"`
	ZoneType  string      `json:"zone_type"`        // "circle" | "polygon"
	Center    *[2]float64 `json:"center,omitempty"` // [lng, lat]
	RadiusM   *float64    `json:"radius_m,omitempty"`
	Polygon   *string     `json:"polygon,omitempty"` // GeoJSON Polygon string
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// EnrichmentSettings holds user preferences for activity enrichment.
type EnrichmentSettings struct {
	UserID                  string  `json:"user_id"`
	EnableSummitDetection   bool    `json:"enable_summit_detection"`
	EnableWeatherEnrichment bool    `json:"enable_weather_enrichment"`
	EnableStopDetection     bool    `json:"enable_stop_detection"`
	EnableAscentDetection   bool    `json:"enable_ascent_detection"`
	EnableAutoNaming        bool    `json:"enable_auto_naming"`
	AutoTitleDisplayPolicy  string  `json:"auto_title_display_policy"`
	EnableLapDetection      bool    `json:"enable_lap_detection"`
	ClimbMinGradientPct     float64 `json:"climb_min_gradient_pct"`
	ClimbMinElevationM      float64 `json:"climb_min_elevation_m"`
	RoundTripThresholdM     float64 `json:"round_trip_threshold_m"`
	OCRInvoicePrompt        *string `json:"ocr_invoice_prompt,omitempty"`
	OCRGearPrompt           *string `json:"ocr_gear_prompt,omitempty"`

	// Detection module flags (Migration 000192).
	// Each flag controls whether the corresponding enrichment module runs.
	// Default: true (all modules enabled for new and existing users).
	// Note: module string literals ("summits", "lifts" etc.) in Go/NATS are stable identifiers.
	EnableForestDetection        bool `json:"enable_forest_detection"`
	EnableWaterDetection         bool `json:"enable_water_detection"`
	EnableSettlementDetection    bool `json:"enable_settlement_detection"`
	EnableBorderDetection        bool `json:"enable_border_detection"`
	EnableLiftDetection          bool `json:"enable_lift_detection"`
	EnableLiftDetectionOSM       bool `json:"enable_lift_detection_osm"`
	EnableLiftDetectionHeuristic bool `json:"enable_lift_detection_heuristic"`
	EnableSurfaceDetection       bool `json:"enable_surface_detection"`
	EnableDifficultyScales       bool `json:"enable_difficulty_scales"`
	EnableIntervalDetection      bool `json:"enable_interval_detection"`
	EnableEmbeddings             bool `json:"enable_embeddings"`

	// Automatic correction of physically impossible device totals (default
	// true). Affects new imports and re-checks; existing automatic decisions
	// stay. The value check reads the column directly
	// (database/value_totals.go).
	EnableValueAutoCorrection bool `json:"enable_value_auto_correction"`

	// Photo preview size: one of the imageutil.PreviewSize values.
	PhotoPreviewSize string `json:"photo_preview_size"`

	// Terra incognita buffer radius in meters (default 1000, Migration 000121).
	TerraIncognitaRadiusM int `json:"terra_incognita_radius_m"`

	// Route duplicate detection thresholds (Migration 000143)
	RouteDuplicateHausdorffM   float64 `json:"route_duplicate_hausdorff_m"`
	RouteDuplicateLengthDiffKm float64 `json:"route_duplicate_length_diff_km"`

	// Number of frames to extract from videos for CLIP embedding (1–10, Migration 000146).
	VideoClipFrames int `json:"video_clip_frames"`

	// pHash Hamming-distance threshold for photo deduplication (1–10, Migration 000149).
	PhashThresholdBits int `json:"phash_threshold_bits"`

	// External reverse-geocode fallback (Migration 000300).
	// Used ONLY when primary PostGIS/osm_boundaries query returns empty (no local OSM data).
	// "off" (default) = no external requests; "nominatim" and "photon" hit public APIs.
	GeocodeFallbackProvider string  `json:"geocode_fallback_provider"`
	GeocodeFallbackURL      *string `json:"geocode_fallback_url,omitempty"` // optional custom URL (self-hosted proxy)
	GeocodeFallbackTimeoutS int     `json:"geocode_fallback_timeout_s"`

	// Summit detection snap radius in meters (10–150, default 80, Migration 000315).
	SummitDetectionRadiusM float64 `json:"summit_detection_radius_m"`

	// GeosearchOnlineEnabled lets the place search ask the instance's online
	// search service when the local map data has no match (house numbers,
	// postcodes, places outside the imported regions). Off by default.
	GeosearchOnlineEnabled bool `json:"geosearch_online_enabled"`
}

// Gear represents a piece of equipment.
type Gear struct {
	ID                        string                      `json:"id"`
	UserID                    string                      `json:"user_id"`
	Name                      string                      `json:"name"`
	Type                      string                      `json:"type"`
	Scope                     string                      `json:"scope"`
	SubType                   *string                     `json:"sub_type,omitempty"`
	Brand                     *string                     `json:"brand,omitempty"`
	Model                     *string                     `json:"model,omitempty"`
	TotalDistanceM            float64                     `json:"total_distance_m"`
	TotalTimeS                int64                       `json:"total_time_s"`        // operating time: device timer, else moving time, else duration
	TotalMovingTimeS          int64                       `json:"total_moving_time_s"` // moving time; 0 for activities without GPS
	TotalElevationGainM       float64                     `json:"total_elevation_gain_m"`
	TotalElevationLossM       float64                     `json:"total_elevation_loss_m"`
	TotalActivities           int                         `json:"total_activities"`
	PurchasedAt               *string                     `json:"purchased_at,omitempty"`
	RetiredAt                 *string                     `json:"retired_at,omitempty"`
	IsRetired                 bool                        `json:"is_retired"`
	Status                    string                      `json:"status"`
	DefaultSportPredicates    []gear.GearDefaultPredicate `json:"default_sport_predicates"`
	ApplicableSportPredicates []gear.GearDefaultPredicate `json:"applicable_sport_predicates"`
	EffectiveSportPredicates  []gear.GearDefaultPredicate `json:"effective_sport_predicates"` // read-only, derived on read; see gear.EffectiveSportPredicates
	Attributes                map[string]any              `json:"attributes,omitempty"`
	Modifiers                 map[string]any              `json:"modifiers,omitempty"`
	Currency                  string                      `json:"currency,omitempty"` // read-only: of the prices recorded with the equipment and its components; empty when unknown
	Notes                     *string                     `json:"notes,omitempty"`
	ReviewStatus              string                      `json:"review_status,omitempty"`
	WeightG                   *int                        `json:"weight_g,omitempty"`
	PurchasePrice             *float64                    `json:"purchase_price,omitempty"` // read-only: stated by the document of an item pending review, in Currency
	SourceDocumentID          *string                     `json:"source_document_id,omitempty"`
	Components                []GearComponent             `json:"components,omitempty"`
	CreatedAt                 time.Time                   `json:"created_at"`
}

// GearCreate is the request body for creating a gear item.
//
// DefaultSportPredicates and ApplicableSportPredicates use three-state pointer
// semantics so the JSON decoder can distinguish "field absent or null" from
// "explicit empty array":
//   - nil pointer (field absent or null) → fall back: prefer ApplicableSportPredicates,
//     then DefaultSportPredicates; if both nil, compute defaults from taxonomy.
//   - non-nil pointer to empty slice → explicitly set no sport predicates.
//   - non-nil pointer to non-empty slice → set to the given predicates.
type GearCreate struct {
	// ID is chosen by the server, e.g. for an imported row. Requests cannot set it.
	ID                        string                       `json:"-"`
	Name                      string                       `json:"name"`
	Type                      string                       `json:"type"`
	Scope                     string                       `json:"scope,omitempty"`
	SubType                   *string                      `json:"sub_type,omitempty"`
	Brand                     *string                      `json:"brand,omitempty"`
	Model                     *string                      `json:"model,omitempty"`
	PurchasedAt               *string                      `json:"purchased_at,omitempty"`
	DefaultSportPredicates    *[]gear.GearDefaultPredicate `json:"default_sport_predicates,omitempty"`
	ApplicableSportPredicates *[]gear.GearDefaultPredicate `json:"applicable_sport_predicates,omitempty"`
	Attributes                map[string]any               `json:"attributes,omitempty"`
	Modifiers                 map[string]any               `json:"modifiers,omitempty"`
	Notes                     *string                      `json:"notes,omitempty"`
	// Components is an optional initial list of components for slotted gear
	// types. Each entry is INSERTed; client-supplied IDs are ignored on create.
	Components []GearComponentInput `json:"components,omitempty"`
}

// GearUpdate is the request body for updating a gear item.
//
// Components, DefaultSportPredicates and ApplicableSportPredicates all use
// three-state pointer semantics so the JSON decoder can distinguish "field
// absent or null" from "explicit empty array":
//   - nil pointer (field absent or null) → leave existing value untouched.
//   - non-nil pointer to empty slice    → explicitly clear the field.
//   - non-nil pointer to non-empty slice → replace with the given values.
//
// ApplicableSportPredicates takes precedence over DefaultSportPredicates when
// both are present in a single request.
type GearUpdate struct {
	Name                      *string                      `json:"name,omitempty"`
	Type                      *string                      `json:"type,omitempty"`
	Scope                     *string                      `json:"scope,omitempty"`
	SubType                   *string                      `json:"sub_type,omitempty"`
	Brand                     *string                      `json:"brand,omitempty"`
	Model                     *string                      `json:"model,omitempty"`
	PurchasedAt               *string                      `json:"purchased_at,omitempty"`
	RetiredAt                 *string                      `json:"retired_at,omitempty"`
	IsRetired                 *bool                        `json:"is_retired,omitempty"`
	DefaultSportPredicates    *[]gear.GearDefaultPredicate `json:"default_sport_predicates,omitempty"`
	ApplicableSportPredicates *[]gear.GearDefaultPredicate `json:"applicable_sport_predicates,omitempty"`
	Attributes                map[string]any               `json:"attributes,omitempty"`
	Modifiers                 map[string]any               `json:"modifiers,omitempty"`
	Notes                     *string                      `json:"notes,omitempty"`
	WeightG                   *int                         `json:"weight_g,omitempty"`
	Components                *[]GearComponentInput        `json:"components,omitempty"`
}

// GearComponent represents a component attached to a gear item.
// Mirrors the gear_components row added by migration 000013 + extended by
// 000355 (attributes JSONB, type_key/slot_key classification, descent + time
// + activity totals). Frontend sends slot_key and attributes back; the rest
// is read-only analytics.
type GearComponent struct {
	PartNumber        int64   `json:"part_number"`
	ID                string  `json:"id"`
	GearID            string  `json:"gear_id"`
	ParentComponentID *string `json:"parent_component_id,omitempty"`
	Name              string  `json:"name"`
	Type              string  `json:"type"`
	TypeKey           *string `json:"type_key,omitempty"`
	SlotKey           *string `json:"slot_key,omitempty"`
	// PresetGearTypeKey optionally locks the component to a specific gear_type
	// (or any of its descendants via ParentKey). When set it takes precedence
	// over the implicit TypeKey/SourceGearTypeKey transfer logic.
	PresetGearTypeKey   *string        `json:"preset_gear_type_key,omitempty" db:"preset_gear_type_key"`
	Brand               *string        `json:"brand,omitempty"`
	Model               *string        `json:"model,omitempty"`
	TotalDistanceM      float64        `json:"total_distance_m"`
	TotalElevationGainM float64        `json:"total_elevation_gain_m"`
	TotalElevationLossM float64        `json:"total_elevation_loss_m"`
	TotalTimeS          int64          `json:"total_time_s"`
	TotalMovingTimeS    int64          `json:"total_moving_time_s"`
	TotalActivities     int            `json:"total_activities"`
	Attributes          map[string]any `json:"attributes,omitempty"`
	PurchasePrice       *float64       `json:"purchase_price,omitempty"`
	PurchaseDate        *string        `json:"purchase_date,omitempty"`
	WeightG             *int           `json:"weight_g,omitempty"`
	SerialNumber        *string        `json:"serial_number,omitempty"`
	InstalledAt         *string        `json:"installed_at,omitempty"`
	RemovedAt           *string        `json:"removed_at,omitempty"`
	IsRetired           bool           `json:"is_retired"`
	Status              string         `json:"status"`
	Notes               *string        `json:"notes,omitempty"`
}

// GearComponentInput is the client-supplied subset of GearComponent allowed
// in CreateGear/UpdateGear payloads. ID is optional: empty/missing = INSERT,
// present = UPDATE-by-id (must already belong to the same gear and user).
// Server-side analytics columns (totals, activity counts) and timestamps
// are NEVER accepted from the client.
type GearComponentInput struct {
	ID                string  `json:"id,omitempty"`
	ParentComponentID *string `json:"parent_component_id,omitempty"`
	Name              string  `json:"name"`
	Type              string  `json:"type"`
	TypeKey           *string `json:"type_key,omitempty"`
	SlotKey           *string `json:"slot_key,omitempty"`
	// PresetGearTypeKey see GearComponent.PresetGearTypeKey.
	PresetGearTypeKey *string        `json:"preset_gear_type_key,omitempty" db:"preset_gear_type_key"`
	Brand             *string        `json:"brand,omitempty"`
	Model             *string        `json:"model,omitempty"`
	Attributes        map[string]any `json:"attributes,omitempty"`
	PurchasePrice     *float64       `json:"purchase_price,omitempty"`
	PurchaseDate      *string        `json:"purchase_date,omitempty"`
	WeightG           *int           `json:"weight_g,omitempty"`
	SerialNumber      *string        `json:"serial_number,omitempty"`
	IsRetired         *bool          `json:"is_retired,omitempty"`
	Notes             *string        `json:"notes,omitempty"`
}

// GearComponentCreate is the request body for creating a gear component.
type GearComponentCreate struct {
	// ID is chosen by the server, e.g. for an imported row. Requests cannot set it.
	ID                string   `json:"-"`
	Name              string   `json:"name"`
	Type              string   `json:"type"`
	ParentComponentID *string  `json:"parent_component_id,omitempty"`
	Brand             *string  `json:"brand,omitempty"`
	Model             *string  `json:"model,omitempty"`
	PurchasePrice     *float64 `json:"purchase_price,omitempty"`
	PurchaseDate      *string  `json:"purchase_date,omitempty"`
	WeightG           *int     `json:"weight_g,omitempty"`
	SerialNumber      *string  `json:"serial_number,omitempty"`
	Notes             *string  `json:"notes,omitempty"`
	// PresetGearTypeKey see GearComponent.PresetGearTypeKey.
	PresetGearTypeKey *string `json:"preset_gear_type_key,omitempty" db:"preset_gear_type_key"`
}

// ComponentAssignment represents a historical assignment of a component to a gear item.
type ComponentAssignment struct {
	ID              string         `json:"id"`
	ComponentID     string         `json:"component_id"`
	GearID          string         `json:"gear_id"`
	InstalledAt     string         `json:"installed_at"`
	RemovedAt       *string        `json:"removed_at,omitempty"`
	DistanceM       float64        `json:"distance_m"`
	ElevationGainM  float64        `json:"elevation_gain_m"`
	ElevationLossM  float64        `json:"elevation_loss_m"`
	MovingTimeS     int64          `json:"moving_time_s"`
	TimeS           int64          `json:"time_s"`
	ActivitiesCount int            `json:"activities_count"`
	Attributes      map[string]any `json:"attributes,omitempty"`
	Notes           *string        `json:"notes,omitempty"`
}

// ChainRotationGroup represents a chain rotation group for a gear item.
type ChainRotationGroup struct {
	ID                    string                `json:"id"`
	UserID                string                `json:"user_id"`
	GearID                string                `json:"gear_id"`
	Name                  string                `json:"name"`
	SwapIntervalKM        *float64              `json:"swap_interval_km,omitempty"`
	SwapIntervalHM        *float64              `json:"swap_interval_hm,omitempty"`
	SwapIntervalMetricKey *string               `json:"swap_interval_metric_key,omitempty"`
	SwapIntervalValue     *float64              `json:"swap_interval_value,omitempty"`
	Members               []ChainRotationMember `json:"members"`
	CreatedAt             string                `json:"created_at"`
}

// ChainRotationMember represents a member within a chain rotation group.
type ChainRotationMember struct {
	ID                  string  `json:"id"`
	GroupID             string  `json:"group_id"`
	ComponentID         string  `json:"component_id"`
	ComponentName       string  `json:"component_name,omitempty"`
	Position            int     `json:"position"`
	IsActive            bool    `json:"is_active"`
	TotalDistanceM      float64 `json:"total_distance_m"`
	TotalElevationGainM float64 `json:"total_elevation_gain_m"`
	TotalElevationLossM float64 `json:"total_elevation_loss_m"`
	TotalMovingTimeS    int64   `json:"total_moving_time_s"`
	TotalTimeS          int64   `json:"total_time_s"`
	TotalActivities     int     `json:"total_activities"`
	LastSwappedAt       *string `json:"last_swapped_at,omitempty"`
}

// GearServiceEvent represents a service event performed on a component.
type GearServiceEvent struct {
	IntervalIDs    []string           `json:"interval_ids,omitempty"`
	Charges        []ServiceCharge    `json:"charges,omitempty"`
	ID             string             `json:"id"`
	ComponentID    string             `json:"component_id"`
	IntervalID     *string            `json:"interval_id,omitempty"`
	PerformedAt    string             `json:"performed_at"`
	DistanceAtM    *float64           `json:"distance_at_m,omitempty"`
	Description    *string            `json:"description,omitempty"`
	Cost           *float64           `json:"cost,omitempty"`
	Notes          *string            `json:"notes,omitempty"`
	MetricSnapshot map[string]float64 `json:"metric_snapshot,omitempty"`
	CreatedAt      string             `json:"created_at"`
}

// ServiceCharge retains split costs in their own currencies.
type ServiceCharge struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

// ComponentTypePreset represents a predefined component type.
type ComponentTypePreset struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	Category             string   `json:"category"`
	GearType             *string  `json:"gear_type,omitempty"`
	DefaultIntervalType  *string  `json:"default_interval_type,omitempty"`
	DefaultIntervalValue *float64 `json:"default_interval_value,omitempty"`
	TrackElevation       bool     `json:"track_elevation"`
	SortOrder            int      `json:"sort_order"`
}

// GearServiceInterval represents a maintenance schedule for a component.
type GearServiceInterval struct {
	Conditions             []ServiceCondition `json:"conditions,omitempty"`
	ID                     string             `json:"id"`
	ComponentID            string             `json:"component_id"`
	Name                   string             `json:"name"`
	IntervalType           string             `json:"interval_type"` // legacy alias for metric_key
	MetricKey              string             `json:"metric_key"`
	IntervalValue          float64            `json:"interval_value"`
	CurrentValue           *float64           `json:"current_value,omitempty"` // use since the last service; absent when unknown
	IsRecurring            bool               `json:"is_recurring"`
	LastServiceAt          *string            `json:"last_service_at,omitempty"`
	LastServiceDistanceM   *float64           `json:"last_service_distance_m,omitempty"`
	LastServiceMetricValue *float64           `json:"last_service_metric_value,omitempty"`
	NextDueAt              *string            `json:"next_due_at,omitempty"`
}

type ServiceCondition struct {
	MetricKey     string  `json:"metric_key"`
	IntervalValue float64 `json:"interval_value"`
}

// GearServiceIntervalCreate is the request body for creating a maintenance interval.
type GearServiceIntervalCreate struct {
	Name          string  `json:"name"`
	MetricKey     string  `json:"metric_key"`
	IntervalValue float64 `json:"interval_value"`
	IsRecurring   *bool   `json:"is_recurring,omitempty"`
	LastServiceAt *string `json:"last_service_at,omitempty"`
}

// GearServiceIntervalUpdate is the request body for updating a maintenance interval.
type GearServiceIntervalUpdate struct {
	Name          *string  `json:"name,omitempty"`
	MetricKey     *string  `json:"metric_key,omitempty"`
	IntervalValue *float64 `json:"interval_value,omitempty"`
	IsRecurring   *bool    `json:"is_recurring,omitempty"`
	LastServiceAt *string  `json:"last_service_at,omitempty"`
}

// MaintenanceAlert represents a maintenance alert for a component.
type MaintenanceAlert struct {
	IntervalID     string  `json:"interval_id"`
	GearID         string  `json:"gear_id"`
	GearName       string  `json:"gear_name"`
	ComponentID    string  `json:"component_id"`
	ComponentName  string  `json:"component_name"`
	IntervalName   string  `json:"interval_name"`
	IntervalType   string  `json:"interval_type"`
	IsOverdue      bool    `json:"is_overdue"`
	CurrentValue   float64 `json:"current_value"`
	ThresholdValue float64 `json:"threshold_value"`
	// Unconfirmed marks a value from earlier records whose interval start is
	// not proven; the reminder waits for clarification.
	Unconfirmed bool `json:"unconfirmed,omitempty" db:"-"`
	// IntervalKey names the catalog default behind the interval, so that its
	// name can follow the display language.
	IntervalKey string `json:"interval_key,omitempty" db:"-"`
	// DueOn is the calendar date of a deadline, which counts no usage.
	DueOn string `json:"due_on,omitempty" db:"-"`
	// Unit belongs to the values of a measurement; those of a usage metric
	// follow from the metric.
	Unit string `json:"unit,omitempty" db:"-"`
}

// AutomationRule represents a user-defined automation rule.
type RuleDiagnostic struct {
	Path string `json:"path"`
	Code string `json:"code"`
}

type AutomationRule struct {
	Version            int              `json:"version"`
	UpdatedAt          time.Time        `json:"updated_at"`
	DeliveryEnabled    bool             `json:"delivery_enabled"`
	ValidationWarnings []RuleDiagnostic `json:"validation_warnings,omitempty"`

	ID               string          `json:"id"`
	UserID           string          `json:"user_id"`
	Name             string          `json:"name"`
	IsActive         bool            `json:"is_active"`
	Priority         int             `json:"priority"`
	Conditions       json.RawMessage `json:"conditions"`
	ConditionsLogic  string          `json:"conditions_logic"`
	ConditionGroups  json.RawMessage `json:"condition_groups"`
	Actions          json.RawMessage `json:"actions"`
	TimesApplied     int             `json:"times_applied"`
	CreatedAt        time.Time       `json:"created_at"`
	IsSystem         bool            `json:"is_system"`
	SystemType       *string         `json:"system_type"`
	TriggerEvent     string          `json:"trigger_event"          db:"trigger_event"`
	StopOnMatch      bool            `json:"stop_on_match"          db:"stop_on_match"`
	ApplyRetroactive bool            `json:"apply_retroactively"    db:"apply_retroactively"`
	LastEvaluatedAt  *time.Time      `json:"last_evaluated_at,omitempty" db:"last_evaluated_at"`
	LastMatchedCount int             `json:"last_matched_count"     db:"last_matched_count"`
	LastWarningAt    *time.Time      `json:"last_warning_at,omitempty" db:"last_warning_at"`
	LastWarningCode  *string         `json:"last_warning_code,omitempty" db:"last_warning_code"`
	LastWarningMsg   *string         `json:"last_warning_message,omitempty" db:"last_warning_message"`
	Branches         json.RawMessage `json:"branches,omitempty"     db:"branches"`
}

// HasBranches reports whether the rule has a non-empty branches array.
func (r AutomationRule) HasBranches() bool {
	return HasNonEmptyBranches(r.Branches)
}

// HasNonEmptyBranches reports whether raw holds at least one branch. Absent,
// whitespace-only, null and empty arrays (in any JSON formatting, e.g. "[ ]")
// count as empty. Content that is not a valid JSON array (malformed JSON, an
// object, a scalar) counts as non-empty, so callers route it into branch
// validation, which rejects it, instead of silently treating it as absent.
func HasNonEmptyBranches(raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var branches []json.RawMessage
	if err := json.Unmarshal(raw, &branches); err != nil {
		return true
	}
	return len(branches) > 0
}

// AutomationRuleCreate is the request body for creating an automation rule.
type AutomationRuleCreate struct {
	IsActive         *bool           `json:"is_active,omitempty"`
	Name             string          `json:"name"`
	Priority         int             `json:"priority"`
	Conditions       json.RawMessage `json:"conditions"`
	ConditionsLogic  string          `json:"conditions_logic"`
	ConditionGroups  json.RawMessage `json:"condition_groups"`
	Actions          json.RawMessage `json:"actions"`
	TriggerEvent     string          `json:"trigger_event"`
	StopOnMatch      bool            `json:"stop_on_match"`
	ApplyRetroactive bool            `json:"apply_retroactively"`
	Branches         json.RawMessage `json:"branches,omitempty"`
}

// AutomationRuleUpdate is the request body for updating an automation rule.
type AutomationRuleUpdate struct {
	ExpectedVersion  *int             `json:"version,omitempty"`
	Name             *string          `json:"name,omitempty"`
	IsActive         *bool            `json:"is_active,omitempty"`
	Priority         *int             `json:"priority,omitempty"`
	Conditions       *json.RawMessage `json:"conditions,omitempty"`
	ConditionsLogic  *string          `json:"conditions_logic,omitempty"`
	ConditionGroups  *json.RawMessage `json:"condition_groups,omitempty"`
	Actions          *json.RawMessage `json:"actions,omitempty"`
	TriggerEvent     *string          `json:"trigger_event,omitempty"`
	StopOnMatch      *bool            `json:"stop_on_match,omitempty"`
	ApplyRetroactive *bool            `json:"apply_retroactively,omitempty"`
	Branches         json.RawMessage  `json:"branches,omitempty"`
}

// RequiresValidation allows a rename or deactivation even when the
// existing rule no longer satisfies the current definition checks.
func (u *AutomationRuleUpdate) RequiresValidation() bool {
	return u.Conditions != nil || u.ConditionGroups != nil || u.ConditionsLogic != nil ||
		u.Actions != nil || u.Branches != nil || u.TriggerEvent != nil || u.Priority != nil ||
		u.StopOnMatch != nil || u.ApplyRetroactive != nil || (u.IsActive != nil && *u.IsActive)
}

// A JSON null explicitly clears groups. A missing key preserves them.
func (u *AutomationRuleUpdate) UnmarshalJSON(data []byte) error {
	type patch AutomationRuleUpdate
	var fields struct {
		*patch
		Groups json.RawMessage `json:"condition_groups"`
	}
	fields.patch = (*patch)(u)
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields.Groups != nil {
		u.ConditionGroups = &fields.Groups
	}
	return nil
}

// BikeSetup represents a saved bike configuration/setup.
type BikeSetup struct {
	ID              string          `json:"id"`
	GearID          string          `json:"gear_id"`
	Name            string          `json:"name"`
	RiderWeightKg   *float64        `json:"rider_weight_kg,omitempty"`
	IntendedUse     *string         `json:"intended_use,omitempty"`
	Notes           *string         `json:"notes,omitempty"`
	SuspensionFront json.RawMessage `json:"suspension_front,omitempty"`
	SuspensionRear  json.RawMessage `json:"suspension_rear,omitempty"`
	Tires           json.RawMessage `json:"tires,omitempty"`
	ContactPoints   json.RawMessage `json:"contact_points,omitempty"`
	Brakes          json.RawMessage `json:"brakes,omitempty"`
	Drivetrain      json.RawMessage `json:"drivetrain,omitempty"`
	IsActive        bool            `json:"is_active"`
	// ComponentSnapshot is an optional passive snapshot of gear_components at
	// save time. Versioned envelope: {version, captured_at, components:[...]}.
	// Activation does NOT mutate live gear_components; snapshot is read-only history.
	ComponentSnapshot json.RawMessage `json:"component_snapshot,omitempty" db:"component_snapshot"`
	CreatedAt         string          `json:"created_at"`
	UpdatedAt         string          `json:"updated_at"`
}

// BikeSetupCreate is the request body for creating a bike setup.
// CaptureComponents instructs the server to build a component_snapshot from
// the current gear_components state at write time. The client must not supply
// the raw snapshot — the server captures it server-side to prevent drift.
type BikeSetupCreate struct {
	Name              string          `json:"name"`
	RiderWeightKg     *float64        `json:"rider_weight_kg,omitempty"`
	IntendedUse       *string         `json:"intended_use,omitempty"`
	Notes             *string         `json:"notes,omitempty"`
	SuspensionFront   json.RawMessage `json:"suspension_front,omitempty"`
	SuspensionRear    json.RawMessage `json:"suspension_rear,omitempty"`
	Tires             json.RawMessage `json:"tires,omitempty"`
	ContactPoints     json.RawMessage `json:"contact_points,omitempty"`
	Brakes            json.RawMessage `json:"brakes,omitempty"`
	Drivetrain        json.RawMessage `json:"drivetrain,omitempty"`
	IsActive          bool            `json:"is_active"`
	CaptureComponents bool            `json:"capture_components,omitempty"`
}

// BikeSetupUpdate is the request body for updating a bike setup.
// CaptureComponents three-state: nil = leave snapshot as-is; *true = re-capture
// from current gear_components; *false = clear snapshot (set to NULL).
type BikeSetupUpdate struct {
	Name              *string         `json:"name,omitempty"`
	RiderWeightKg     *float64        `json:"rider_weight_kg,omitempty"`
	IntendedUse       *string         `json:"intended_use,omitempty"`
	Notes             *string         `json:"notes,omitempty"`
	SuspensionFront   json.RawMessage `json:"suspension_front,omitempty"`
	SuspensionRear    json.RawMessage `json:"suspension_rear,omitempty"`
	Tires             json.RawMessage `json:"tires,omitempty"`
	ContactPoints     json.RawMessage `json:"contact_points,omitempty"`
	Brakes            json.RawMessage `json:"brakes,omitempty"`
	Drivetrain        json.RawMessage `json:"drivetrain,omitempty"`
	IsActive          *bool           `json:"is_active,omitempty"`
	CaptureComponents *bool           `json:"capture_components,omitempty"`
}

// MaxGearDocumentBytes is the largest file of a gear document. The upload dialog
// states the same limit (MAX_DOCUMENT_BYTES).
const MaxGearDocumentBytes = 30 << 20

// GearDocument represents a document/image attached to a gear item.
type GearDocument struct {
	ID               string          `json:"id"`
	UserID           string          `json:"user_id"`
	GearID           *string         `json:"gear_id"`
	ComponentID      *string         `json:"component_id"`
	ServiceEventID   *string         `json:"service_event_id"`
	DocType          string          `json:"doc_type"`
	Title            *string         `json:"title"`
	OriginalFilename string          `json:"original_filename"`
	ContentType      string          `json:"content_type"`
	FileSizeBytes    int64           `json:"file_size_bytes"`
	FileHash         *string         `json:"file_hash,omitempty"`
	FileID           *string         `json:"file_id,omitempty"` // user_files registry ID
	DocumentDate     *string         `json:"document_date,omitempty"`
	DocumentAmount   *float64        `json:"document_amount,omitempty"`
	DocumentCurrency *string         `json:"document_currency,omitempty"`
	ExtractedText    *string         `json:"extracted_text,omitempty"`
	ExtractedData    json.RawMessage `json:"extracted_data,omitempty"`
	ProcessingStatus string          `json:"processing_status"`
	CreatedAt        time.Time       `json:"created_at"`
}

// GearReviewRequest is the request body for PATCH /gear/{id}/review.
type GearReviewRequest struct {
	ReviewStatus string `json:"review_status"` // confirmed | rejected
}

// ActivityStop represents a detected stop within an activity.
type ActivityStop struct {
	ID          string    `json:"id"`
	StartedAt   time.Time `json:"started_at"`
	EndedAt     time.Time `json:"ended_at"`
	DurationS   int       `json:"duration_s"`
	Lat         *float64  `json:"lat,omitempty"`
	Lng         *float64  `json:"lng,omitempty"`
	Name        *string   `json:"name,omitempty"`
	PoiType     *string   `json:"poi_type,omitempty"     db:"poi_type"`
	PoiName     *string   `json:"poi_name,omitempty"     db:"poi_name"`
	PoiOsmID    *int64    `json:"poi_osm_id,omitempty"   db:"poi_osm_id"`
	PoiCategory *string   `json:"poi_category,omitempty" db:"poi_category"`
	Confidence  *string   `json:"confidence,omitempty"`
}

// EnrichmentModuleStatus represents the status of a single Stage-2 enrichment module.
type EnrichmentModuleStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "completed", "error", "no_data", "pending"
	Error  string `json:"error,omitempty"`
	Count  int    `json:"count"`
}

// TagActivity is a lightweight activity summary for tag popups.
type TagActivity struct {
	ID            string    `json:"id"`
	Title         *string   `json:"title"`
	DisplayTitle  *string   `json:"display_title,omitempty"`
	TitleAuto     *string   `json:"title_auto,omitempty"`
	TitleIsManual bool      `json:"title_is_manual,omitempty"`
	StartedAt     time.Time `json:"started_at"`
	SportType     string    `json:"sport_type"`
	DistanceM     *float64  `json:"distance_m,omitempty"`
	Timezone      *string   `json:"timezone,omitempty"`
	// TaggedActivityIDs are the recordings of the activity that have the tag:
	// itself, legs or other devices. There is at least one.
	TaggedActivityIDs []string `json:"tagged_activity_ids"`
}

// TimeInZoneData represents time spent in a specific training zone.
type TimeInZoneData struct {
	ZoneType     string // "hr", "power", "speed", "cadence"
	ZoneIndex    int
	ZoneHigh     float64 // zone upper boundary (bpm / watts / m/s / rpm)
	Seconds      int
	LapID        *string `json:"lap_id,omitempty"`
	SegmentLapID *string `json:"segment_lap_id,omitempty"`
}

// GearCostSummary represents the cost overview for a gear item.
type GearCostSummary struct {
	GearID      string   `json:"gear_id"`
	UserID      string   `json:"user_id"`
	Name        string   `json:"name"`
	TotalCost   float64  `json:"total_cost"`
	Currency    string   `json:"currency"`
	CostPerKm   *float64 `json:"cost_per_km,omitempty"`
	CostPerHour *float64 `json:"cost_per_hour,omitempty"`
}

type ActivityGearAssignment struct {
	ID        string  `json:"id"`
	GearID    string  `json:"gear_id"`
	GearName  string  `json:"gear_name"`
	GearType  string  `json:"gear_type"`
	RoleKey   string  `json:"role_key"`
	RoleLabel string  `json:"role_label"` // German schema label; clients localize from RoleKey
	Quantity  float64 `json:"quantity"`
}

// TimeInZone is the API response for a single zone.
type TimeInZone struct {
	ZoneType     string   `json:"zone_type"`
	ZoneIndex    int      `json:"zone_index"`
	ZoneHigh     *float64 `json:"zone_high,omitempty"`
	Seconds      int      `json:"seconds"`
	LapID        *string  `json:"lap_id,omitempty"`
	SegmentLapID *string  `json:"segment_lap_id,omitempty"`
}

// ZoneDistributionResponse is the API response for zone distribution.
type ZoneDistributionResponse struct {
	HRZones     []TimeInZone `json:"hr_zones"`
	PowerZones  []TimeInZone `json:"power_zones"`
	HasFitZones bool         `json:"has_fit_zones"`
}

// PowerCurvePoint is a single point on the power duration curve.
type PowerCurvePoint struct {
	DurationS   int      `json:"duration_s"`
	PowerW      float64  `json:"power_w"`
	PowerWPerKg *float64 `json:"power_w_per_kg,omitempty"`
}

// PowerCurveResponse is the API response for the power duration curve.
type PowerCurveResponse struct {
	Points   []PowerCurvePoint `json:"points"`
	FtpW     *int              `json:"ftp_w,omitempty"`
	WeightKg *float32          `json:"weight_kg,omitempty"`
}

// WeatherReading is one weather snapshot for an activity.
// An activity has 0–2 readings stored in the activity_weather table.
type WeatherReading struct {
	ID              string    `json:"id"`
	ReadingType     string    `json:"reading_type"` // single|start|summit|midpoint
	Label           *string   `json:"label,omitempty"`
	RecordedAt      time.Time `json:"recorded_at"`
	Lat             *float64  `json:"lat,omitempty"`
	Lng             *float64  `json:"lng,omitempty"`
	ElevationM      *float64  `json:"elevation_m,omitempty"`
	TempC           *float64  `json:"temp_c,omitempty"`
	ApparentTempC   *float64  `json:"apparent_temp_c,omitempty"`
	PrecipitationMM *float64  `json:"precipitation_mm,omitempty"`
	WindSpeedMS     *float64  `json:"wind_speed_ms,omitempty"`
	WindGustsMS     *float64  `json:"wind_gusts_ms,omitempty"`
	Humidity        *int      `json:"humidity,omitempty"`
	UVIndex         *float64  `json:"uv_index,omitempty"`
	FreezingLevelM  *float64  `json:"freezing_level_m,omitempty"`
	Condition       *string   `json:"condition,omitempty"`
	Tags            []string  `json:"tags,omitempty"`
	Model           *string   `json:"model,omitempty"`
}

// WeatherPrefs holds the user's configurable weather behaviour settings.
type WeatherPrefs struct {
	ReadingMode        string   `json:"reading_mode"`
	MountainThresholdM int      `json:"mountain_threshold_m"`
	LongDurationS      int      `json:"long_duration_s"`
	DisplayFields      []string `json:"display_fields"`
	AutoTags           bool     `json:"auto_tags"`
}

// DefaultWeatherPrefs returns the application defaults (matches migration 000168 defaults).
func DefaultWeatherPrefs() WeatherPrefs {
	return WeatherPrefs{
		ReadingMode:        "auto",
		MountainThresholdM: 500,
		LongDurationS:      14400,
		AutoTags:           true,
		DisplayFields: []string{
			"temp_c", "apparent_temp_c", "precipitation_mm",
			"wind_speed_ms", "humidity", "condition",
		},
	}
}
