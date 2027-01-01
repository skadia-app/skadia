package model

import "time"

// HealthOrigin describes where the values of a health record come from. The
// database uses it to decide which of several readings counts.
type HealthOrigin struct {
	ObservedAt       time.Time // when the reading was taken, if it is not part of the key
	ExportState      string    // state of the platform's data, see ExportStateAt
	ExportFile       string    // position in the export, for records without a time
	ExportRecord     int
	FITOffsetSeconds *int      // UTC offset recorded in the device file
	DateOnly         bool      // the source names a date, not a time
	MeasurementKey   string    // recognizes the same measurement in another export
	LegacyKey        string    // the key that earlier versions could give the same measurement
	LegacyAt         time.Time // where earlier versions stored a measurement with that key
	Provisional      []string  // fields whose day was still running when the export was made

	// ByProgram marks an entry a program outside of Skadia sends for the user.
	// It can add values and correct entries of the same kind, and nothing else.
	ByProgram bool

	// Set on return from a write, for the fields the record offered. NotStored
	// lost to a better source. The stored value of Changed is another one than
	// before.
	NotStored, Changed []string
}

// exportStateLayout is the form of a state with a time. Its length is fixed, and
// it sorts after the day alone, so the database can compare states as text.
const exportStateLayout = "2006-01-02T15:04:05"

// ExportStateAt is the state of values read from the platform at a moment,
// given in the account zone. The state of an archive is a day without a time,
// the last one with data. Of two states of the same day the one with a time is
// the newer one.
func ExportStateAt(local time.Time) string { return local.Format(exportStateLayout) }

// ValidExportState reports whether state has one of the two forms, and returns
// its time, read as UTC.
func ValidExportState(state string) (time.Time, bool) {
	for _, layout := range []string{time.DateOnly, exportStateLayout} {
		// Parse alone also accepts fractions and hours of one digit.
		if at, err := time.Parse(layout, state); err == nil && at.Format(layout) == state {
			return at, true
		}
	}
	return time.Time{}, false
}

// RunningInExport reports whether a day (YYYY-MM-DD) was not over yet when the
// platform had this state. Its values are provisional. Only the day of the state
// counts, not its time.
func RunningInExport(day, state string) bool {
	return state != "" && day >= state[:min(len(state), len(time.DateOnly))]
}

// ManualSource is the source of a health value entered by a person. With
// override it replaces a value that another source has provided.
func ManualSource(override bool) string {
	if override {
		return "manual_override"
	}
	return "manual"
}

// IsManualSource reports whether a person entered the value, see ManualSource.
func IsManualSource(source string) bool {
	return source == ManualSource(false) || source == ManualSource(true)
}

// EarliestMeasurementYear excludes mistyped years such as 0026 from measurements and segment changes.
const EarliestMeasurementYear = 1900

var earliestMeasurement = time.Date(EarliestMeasurementYear, 1, 1, 0, 0, 0, 0, time.UTC)

// ValidMeasurementTime reports whether a person can have measured something at
// this time. The clock of the device may be up to an hour ahead.
func ValidMeasurementTime(at time.Time) bool {
	return !at.Before(earliestMeasurement) && !at.After(time.Now().Add(time.Hour))
}

// ValidMeasurementDay is ValidMeasurementTime for a calendar day, given as its
// midnight in UTC. It accepts the present day of every time zone.
func ValidMeasurementDay(day time.Time) bool {
	return !day.Before(earliestMeasurement) && !day.After(time.Now().Add(14*time.Hour))
}

// HealthDailySummary aggregates daily activity and wellness metrics.
type HealthDailySummary struct {
	Origin              HealthOrigin `json:"-"`
	UserID              string       `json:"user_id"`
	CalendarDate        string       `json:"calendar_date"` // YYYY-MM-DD
	TotalSteps          *int         `json:"total_steps"`
	StepGoal            *int         `json:"step_goal"`
	TotalDistanceM      *float64     `json:"total_distance_m"`
	ActiveSeconds       *int         `json:"active_seconds"`
	HighlyActiveSeconds *int         `json:"highly_active_seconds"`
	RestingHeartRate    *int         `json:"resting_heart_rate"`
	// RestingHeartRateOrigin is "measured", or "unknown" for values stored
	// before sources were recorded, which may be a seven-day mean.
	RestingHeartRateOrigin *string   `json:"resting_heart_rate_origin,omitempty"`
	RestingHeartRate7dAvg  *int      `json:"resting_heart_rate_7d_avg,omitempty"`
	MinHeartRate           *int      `json:"min_heart_rate"`
	MaxHeartRate           *int      `json:"max_heart_rate"`
	TotalCalories          *float64  `json:"total_calories"`
	ActiveCalories         *float64  `json:"active_calories"`
	BmrCalories            *float64  `json:"bmr_calories"`
	StressAvg              *float64  `json:"stress_avg"`
	BodyBatteryMin         *int      `json:"body_battery_min"`
	BodyBatteryMax         *int      `json:"body_battery_max"`
	HydrationML            *float64  `json:"hydration_ml"`
	HydrationGoalML        *float64  `json:"hydration_goal_ml"`
	SourceType             string    `json:"source_type"`
	ExtraData              *string   `json:"extra_data,omitempty"`
	CreatedAt              time.Time `json:"created_at"`
}

// HealthSleep holds sleep stage breakdown and score for a night.
type HealthSleep struct {
	Origin             HealthOrigin `json:"-"`
	UserID             string       `json:"user_id"`
	CalendarDate       string       `json:"calendar_date"` // YYYY-MM-DD
	SleepStartUTC      *time.Time   `json:"sleep_start_utc"`
	SleepEndUTC        *time.Time   `json:"sleep_end_utc"`
	DeepSeconds        *int         `json:"deep_seconds"`
	LightSeconds       *int         `json:"light_seconds"`
	RemSeconds         *int         `json:"rem_seconds"`
	AwakeSeconds       *int         `json:"awake_seconds"`
	SleepSeconds       *int         `json:"sleep_seconds"` // time asleep, derived on read
	ScoreOverall       *int         `json:"score_overall"`
	ScoreQuality       *int         `json:"score_quality"`
	ScoreDuration      *int         `json:"score_duration"`
	ScoreDeep          *int         `json:"score_deep"`
	ScoreRem           *int         `json:"score_rem"`
	RespirationAvg     *float64     `json:"respiration_avg"`
	AwakeCount         *int         `json:"awake_count"`
	RestlessMoments    *int         `json:"restless_moments"`
	AvgSleepStress     *float64     `json:"avg_sleep_stress"`
	ScoreLight         *int16       `json:"score_light,omitempty"`
	ScoreAwakeTime     *int16       `json:"score_awake_time,omitempty"`
	ScoreAwakenings    *int16       `json:"score_awakenings,omitempty"`
	ScoreCombinedAwake *int16       `json:"score_combined_awake,omitempty"`
	ScoreRestlessness  *int16       `json:"score_restlessness,omitempty"` // Garmin restfulness score (msg 346 f10 / sleepScores.restfulnessScore; higher = more restful)
	ScoreInterruptions *int16       `json:"score_interruptions,omitempty"`
	ScoreRecovery      *int16       `json:"score_recovery,omitempty"`
	SourceType         string       `json:"source_type"`
	ExtraData          *string      `json:"extra_data,omitempty"`
	CreatedAt          time.Time    `json:"created_at"`
}

// HealthHRVSnapshot is a single health snapshot measurement (Garmin Health Snapshot feature).
// Contains HRV, heart rate, SpO2, respiration, and stress from a 2-minute measurement.
type HealthHRVSnapshot struct {
	Origin          HealthOrigin `json:"-"`
	UserID          string       `json:"user_id"`
	MeasuredAtUTC   time.Time    `json:"measured_at_utc"`
	RmssdMS         *float64     `json:"rmssd_ms"`
	SdrrMS          *float64     `json:"sdrr_ms"`
	AvgHeartRateBPM *int16       `json:"avg_heart_rate_bpm"`
	SpO2Pct         *int16       `json:"spo2_pct"`
	RespirationBRPM *int16       `json:"respiration_brpm"`
	StressLevel     *int16       `json:"stress_level"`
	Title           *string      `json:"title"`
	TimeOfDay       *string      `json:"time_of_day"`
	SourceType      string       `json:"source_type"`
	ExtraData       *string      `json:"extra_data,omitempty"`
	CreatedAt       time.Time    `json:"created_at,omitzero"`
}

// Kinds of entries in the HRV series.
const (
	HRVSnapshot  = "snapshot"   // a single reading or the night mean of the device
	HRVNightAvg  = "night_avg"  // mean of the 5-minute values of a night
	HRVWeeklyAvg = "weekly_avg" // the platform's weekly mean, in WeeklyAvgMS
)

// HealthHRVEntry is an entry of the HRV series. IsDayValue marks the value
// that counts for its calendar day.
type HealthHRVEntry struct {
	HealthHRVSnapshot
	CalendarDate string   `json:"calendar_date"`
	SeriesKind   string   `json:"series_kind"`
	WeeklyAvgMS  *float64 `json:"weekly_avg_ms,omitempty"`
	IsDayValue   bool     `json:"is_day_value"`
}

// HealthWeightEntry is a single body composition measurement.
type HealthWeightEntry struct {
	Origin             HealthOrigin `json:"-"`
	UserID             string       `json:"user_id"`
	CalendarDate       string       `json:"calendar_date,omitempty"` // day of the measurement, set on reading
	MeasuredAtUTC      time.Time    `json:"measured_at_utc"`
	WeightG            int          `json:"weight_g"`
	BMI                *float64     `json:"bmi"`
	BodyFatPct         *float64     `json:"body_fat_pct"`
	MuscleMassG        *int         `json:"muscle_mass_g"`
	BoneMassG          *int         `json:"bone_mass_g"`
	PercentHydration   *float64     `json:"percent_hydration,omitempty"`
	VisceralFatMassG   *int32       `json:"visceral_fat_mass_g,omitempty"`
	BasalMet           *float64     `json:"basal_met,omitempty"`
	ActiveMet          *float64     `json:"active_met,omitempty"`
	PhysiqueRating     *int16       `json:"physique_rating,omitempty"`
	MetabolicAge       *int16       `json:"metabolic_age,omitempty"`
	VisceralFatRating  *int16       `json:"visceral_fat_rating,omitempty"`
	SubcutaneousFatPct *float64     `json:"subcutaneous_fat_pct,omitempty"`
	ProteinPct         *float64     `json:"protein_pct,omitempty"`
	SkeletalMusclePct  *float64     `json:"skeletal_muscle_pct,omitempty"`
	LeanBodyMassG      *int         `json:"lean_body_mass_g,omitempty"`
	TotalBodyWaterL    *float64     `json:"total_body_water_l,omitempty"`
	SourceType         string       `json:"source_type"`
	ExtraData          *string      `json:"extra_data,omitempty"`
	CreatedAt          time.Time    `json:"created_at"`
}

// HealthWeightCreate is used when manually creating a weight entry.
type HealthWeightCreate struct {
	Override           bool     `json:"override"`
	MeasuredAtUTC      string   `json:"measured_at_utc"` // RFC3339 string
	WeightG            int      `json:"weight_g"`
	BMI                *float64 `json:"bmi"`
	BodyFatPct         *float64 `json:"body_fat_pct"`
	MuscleMassG        *int     `json:"muscle_mass_g"`
	BoneMassG          *int     `json:"bone_mass_g"`
	PercentHydration   *float64 `json:"percent_hydration"`
	VisceralFatMassG   *int32   `json:"visceral_fat_mass_g"`
	BasalMet           *float64 `json:"basal_met"`
	ActiveMet          *float64 `json:"active_met"`
	PhysiqueRating     *int16   `json:"physique_rating"`
	MetabolicAge       *int16   `json:"metabolic_age"`
	VisceralFatRating  *int16   `json:"visceral_fat_rating"`
	SubcutaneousFatPct *float64 `json:"subcutaneous_fat_pct"`
	ProteinPct         *float64 `json:"protein_pct"`
	SkeletalMusclePct  *float64 `json:"skeletal_muscle_pct"`
	LeanBodyMassG      *int     `json:"lean_body_mass_g"`
	TotalBodyWaterL    *float64 `json:"total_body_water_l"`
}

// HealthReadinessScore holds daily readiness and recovery factors.
type HealthReadinessScore struct {
	Origin                 HealthOrigin `json:"-"`
	UserID                 string       `json:"user_id"`
	CalendarDate           string       `json:"calendar_date"` // YYYY-MM-DD
	Score                  *int         `json:"score"`
	Level                  *string      `json:"level"`
	SleepScore             *int         `json:"sleep_score"`
	HRVWeeklyAvgMS         *float64     `json:"hrv_weekly_avg_ms"`
	RecoveryTimeMin        *int         `json:"recovery_time_min"`
	AcwrPct                *float64     `json:"acwr_pct"`
	HRVFactorPct           *float64     `json:"hrv_factor_pct"`
	SleepHistoryFactorPct  *float64     `json:"sleep_history_factor_pct"`
	StressHistoryFactorPct *float64     `json:"stress_history_factor_pct"`
	RecoveryTimeFactorPct  *float64     `json:"recovery_time_factor_pct"`
	SourceType             string       `json:"source_type"`
	ExtraData              *string      `json:"extra_data,omitempty"`
	CreatedAt              time.Time    `json:"created_at"`
}

// Empty reports whether the record holds no measurement.
func (s *HealthReadinessScore) Empty() bool {
	return s.Score == nil && s.Level == nil && s.SleepScore == nil && s.HRVWeeklyAvgMS == nil && s.RecoveryTimeMin == nil &&
		s.AcwrPct == nil && s.HRVFactorPct == nil && s.SleepHistoryFactorPct == nil && s.StressHistoryFactorPct == nil &&
		s.RecoveryTimeFactorPct == nil
}

// HealthTrainingLoad holds daily training load (ATL/CTL/ACWR).
type HealthTrainingLoad struct {
	Origin       HealthOrigin `json:"-"`
	UserID       string       `json:"user_id"`
	CalendarDate string       `json:"calendar_date"` // YYYY-MM-DD
	ATLAcute     *float64     `json:"atl_acute"`
	CTLChronic   *float64     `json:"ctl_chronic"`
	AcwrPct      *float64     `json:"acwr_pct"`
	AcwrStatus   *string      `json:"acwr_status"`
	SourceType   string       `json:"source_type"`
	ExtraData    *string      `json:"extra_data,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
}

// HealthStressSnapshot is a point-in-time stress measurement.
type HealthStressSnapshot struct {
	Origin        HealthOrigin `json:"-"`
	UserID        string       `json:"user_id"`
	CalendarDate  string       `json:"calendar_date,omitempty"` // day of the measurement, set on reading
	MeasuredAtUTC time.Time    `json:"measured_at_utc"`
	StressLevel   *float64     `json:"stress_level"`
	SourceType    string       `json:"source_type"`
	ExtraData     *string      `json:"extra_data,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
}

// HealthSpO2Snapshot is a point-in-time blood oxygen measurement.
type HealthSpO2Snapshot struct {
	Origin        HealthOrigin `json:"-"`
	UserID        string       `json:"user_id"`
	CalendarDate  string       `json:"calendar_date,omitempty"` // day of the measurement, set on reading
	MeasuredAtUTC time.Time    `json:"measured_at_utc"`
	SpO2Pct       *float64     `json:"spo2_pct"`
	Confidence    *int16       `json:"confidence,omitempty"`
	SourceType    string       `json:"source_type"`
	ExtraData     *string      `json:"extra_data,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
}

// HealthBloodPressure is a single blood pressure measurement.
type HealthBloodPressure struct {
	Origin        HealthOrigin `json:"-"`
	UserID        string       `json:"user_id"`
	CalendarDate  string       `json:"calendar_date,omitempty"` // day of the measurement, set on reading
	MeasuredAtUTC time.Time    `json:"measured_at_utc"`
	Systolic      *int         `json:"systolic"`
	Diastolic     *int         `json:"diastolic"`
	Pulse         *int         `json:"pulse"`
	SourceType    string       `json:"source_type"`
	ExtraData     *string      `json:"extra_data,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
}

// HealthFitnessAge holds a computed or device-reported fitness age.
type HealthFitnessAge struct {
	Origin       HealthOrigin `json:"-"`
	UserID       string       `json:"user_id"`
	CalendarDate string       `json:"calendar_date"` // YYYY-MM-DD
	FitnessAge   *float64     `json:"fitness_age"`
	SourceType   string       `json:"source_type"`
	ExtraData    *string      `json:"extra_data,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
}

// HealthHRVNightValue is a 5-minute RMSSD measurement during sleep.
// Sourced from Garmin monitoring FIT files (message 371).
type HealthHRVNightValue struct {
	CalendarDate string    `json:"calendar_date,omitempty"` // day on which the recording ends
	UserID       string    `json:"user_id"`
	TS           time.Time `json:"ts"`
	RmssdMS      float64   `json:"rmssd_ms"`
	SourceType   string    `json:"source_type"`
}

// MonitoringSample represents one row in health_monitoring_samples.
type MonitoringSample struct {
	UserID            string    `json:"-"`
	TS                time.Time `json:"ts"`
	HeartRate         *int16    `json:"heart_rate,omitempty"`
	ActivityType      *int16    `json:"activity_type,omitempty"`
	Intensity         *int16    `json:"intensity,omitempty"`
	TemperatureC      *float64  `json:"temperature_c,omitempty"`
	TemperatureMinC   *float64  `json:"temperature_min_c,omitempty"`
	TemperatureMaxC   *float64  `json:"temperature_max_c,omitempty"`
	Stress            *int16    `json:"stress,omitempty"`
	BodyBattery       *int16    `json:"body_battery,omitempty"`
	RespirationRate   *float64  `json:"respiration_rate,omitempty"`
	SleepLevel        *int16    `json:"sleep_level,omitempty"`
	SpO2Pct           *int16    `json:"spo2_pct,omitempty"`
	SpO2Confidence    *int16    `json:"spo2_confidence,omitempty"`
	WristTemperatureC *float64  `json:"wrist_temperature_c,omitempty"`
}

// ZoneSourceManual is the source of training zones the user entered.
const ZoneSourceManual = "manual_override"

// FITSportRunning is the FIT sport ID of running. Training zones are stored by
// FIT sport.
const FITSportRunning int16 = 1

// Types of training zones.
const (
	ZoneTypeHR    = "hr"
	ZoneTypePower = "power"
	ZoneTypeSpeed = "speed"
	// ZoneTypeThresholds holds the thresholds of a device file without zones.
	ZoneTypeThresholds = "thresholds"
	// ZoneTypeProfile holds thresholds of a sport without zones that come from
	// the profile of an account export or from an activity file.
	ZoneTypeProfile = "profile"
)

// TrainingZone represents a zone configuration for a sport.
type TrainingZone struct {
	ID                       string    `json:"id"`
	UserID                   string    `json:"user_id"`
	Sport                    int16     `json:"sport"`
	SubSport                 int16     `json:"sub_sport"`
	ZoneType                 string    `json:"zone_type"`
	MaxHeartRate             *int16    `json:"max_heart_rate,omitempty"`
	ThresholdHeartRate       *int16    `json:"threshold_heart_rate,omitempty"`
	FunctionalThresholdPower *int32    `json:"functional_threshold_power,omitempty"`
	ThresholdSpeedMps        *float32  `json:"threshold_speed_mps,omitempty"`
	HrCalcType               *int16    `json:"hr_calc_type,omitempty"`
	PwrCalcType              *int16    `json:"pwr_calc_type,omitempty"`
	ZoneNames                []string  `json:"zone_names"`
	ZoneHighs                []float64 `json:"zone_highs"`
	SourceType               string    `json:"source_type"`
	CreatedAt                time.Time `json:"created_at"`
	UpdatedAt                time.Time `json:"updated_at"`
}

// HealthOverview aggregates the most recent value of every health metric.
type HealthOverview struct {
	LatestDailySummary  *HealthDailySummary   `json:"latest_daily_summary"`
	LatestSleep         *HealthSleep          `json:"latest_sleep"`
	LatestHRV           *HealthHRVEntry       `json:"latest_hrv"`
	LatestWeight        *HealthWeightEntry    `json:"latest_weight"`
	LatestReadiness     *HealthReadinessScore `json:"latest_readiness"`
	LatestTrainingLoad  *HealthTrainingLoad   `json:"latest_training_load"`
	LatestStress        *HealthStressSnapshot `json:"latest_stress"`
	LatestSpO2          *HealthSpO2Snapshot   `json:"latest_spo2"`
	LatestBloodPressure *HealthBloodPressure  `json:"latest_blood_pressure"`
	LatestFitnessAge    *HealthFitnessAge     `json:"latest_fitness_age"`
}
