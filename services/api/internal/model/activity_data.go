package model

import (
	"strings"
	"time"
)

// TotalsOrigin names where an imported total (distance, elevation, moving
// time) comes from.
type TotalsOrigin string

const (
	// OriginDeviceSession is a total the recording device wrote into the file.
	OriginDeviceSession TotalsOrigin = "device_session"
	// OriginParserDerived is a total the parser computed from the file's points.
	OriginParserDerived TotalsOrigin = "parser_derived"
	// OriginStreamMin is a moving time the stream lowered below the device timer.
	OriginStreamMin TotalsOrigin = "stream_min"
	// OriginPlatform is a total taken from an external platform payload.
	OriginPlatform TotalsOrigin = "platform"
	// OriginEdited is a total the user changed.
	OriginEdited TotalsOrigin = "edited"
)

// TotalsOrigins holds the origin of each imported total. An empty field means
// the importer did not record it; OrDefault fills it.
type TotalsOrigins struct {
	Distance   TotalsOrigin
	Elevation  TotalsOrigin
	MovingTime TotalsOrigin
	// MovingTimeIsElapsedFallback marks a platform moving time that fell back
	// to the elapsed time because the payload carries no moving time.
	MovingTimeIsElapsedFallback bool
}

// OrDefault fills empty fields with the class the file format implies: a
// platform-linked activity takes its totals from the platform, a FIT file
// from the device session, other files from the parser.
func (o TotalsOrigins) OrDefault(format string, platformLinked bool) TotalsOrigins {
	def := OriginParserDerived
	switch {
	case platformLinked:
		def = OriginPlatform
	case strings.EqualFold(format, "fit"):
		def = OriginDeviceSession
	}
	if o.Distance == "" {
		o.Distance = def
	}
	if o.Elevation == "" {
		o.Elevation = def
	}
	if o.MovingTime == "" {
		o.MovingTime = def
	}
	return o
}

// GearOutcome tells what became of the gear a source names for an activity.
type GearOutcome struct {
	Linked   bool // an assignment changed
	Proposed bool // gear newly waits for a decision of the account
	Inactive bool // gear was stored or retired at the start of the activity
	Missing  bool // gear is no longer, or not yet, gear of the account
}

// Add unites the outcomes of several steps or parts of a recording.
func (o *GearOutcome) Add(other GearOutcome) {
	o.Linked = o.Linked || other.Linked
	o.Proposed = o.Proposed || other.Proposed
	o.Inactive = o.Inactive || other.Inactive
	o.Missing = o.Missing || other.Missing
}

// ActivityData is the parsed result of any activity file (FIT, GPX, TCX).
// All parsers produce this common struct.
type ActivityData struct {
	// ImportPendingHash binds this post-processing attempt to the import
	// that scheduled it. Direct inserts and maintenance jobs leave it empty.
	ImportPendingHash string `json:"-"`
	// ImportGearIDs lists the gear resolved for this owner in source order. It
	// is linked under the activity lock, which also picks the primary item.
	ImportGearIDs []string `json:"-"`
	// ImportGearCandidates is gear the source leaves open for this activity.
	// None of it is assigned; the account chooses.
	ImportGearCandidates []string `json:"-"`
	// ImportGearUnavailable distinguishes an unreadable assignment source
	// from an export with no gear assigned to this activity.
	ImportGearUnavailable bool `json:"-"`
	// ImportGearOutcome is set by the import that settled the gear.
	ImportGearOutcome GearOutcome `json:"-"`

	// MoreRecordings means that the file holds further recordings. The parser
	// reads only the first.
	MoreRecordings bool `json:"-"`

	// Partial marks the values of an activity that shows only a part of the
	// recording (PartOfRecording). A value it lacks is unknown for the part:
	// what is stored stays.
	Partial bool `json:"-"`
	// Reported are the values a service lists for the activity itself, nil
	// without any. The fields below can mix them with those of the recording.
	Reported *ReportedValues `json:"-"`

	FileHash      string
	FileFormat    string // "fit", "gpx", "tcx"
	OriginalName  string
	Source        string // e.g. "Garmin", "Strava", "Komoot", "OSMTracker"
	SourceDevice  string // e.g. "Garmin Instinct 2X Solar", "Wahoo ELEMNT"
	SportType     string // lowercase from typedef.Sport.String()
	SubType       string // lowercase from typedef.SubSport.String()
	FitSportID    int16
	FitSubSportID int16
	StartedAt     time.Time
	EndedAt       time.Time
	ElapsedTimeS  int
	TimerTimeS    *int // Device summary for the entire window, including a recorded zero.
	MovingTimeS   int
	// DeviceMovingTimeS bounds movement before stream refinement.
	// A recording may supply movement without supplying a timer.
	// Only TimerTimeS represents a known timer for the entire window.
	DeviceMovingTimeS int `json:"-"`
	// ExportedMovingTimeS carries the already evaluated whole-window
	// movement from a generated recording, including a measured zero.
	ExportedMovingTimeS *int `json:"-"`

	// TotalsOrigins records where the imported totals come from. It is not
	// persisted; the value plausibility check reads it at import time.
	TotalsOrigins TotalsOrigins `json:"-"`

	DistanceM      float64
	ElevationGainM float64
	ElevationLossM float64
	MaxElevationM  float64
	MinElevationM  float64

	AvgSpeedMS       float64
	MaxSpeedMS       float64
	AvgHeartRate     float64
	MaxHeartRate     int
	AvgPowerW        float64
	MaxPowerW        int
	NormalizedPowerW float64
	AvgCadence       float64
	MaxCadence       int
	AvgTemperatureC  float64
	MinTemperatureC  *float64
	MaxTemperatureC  *float64

	MinHeartRate                 int
	TotalCalories                int
	AerobicTrainingEffect        float64
	AnaerobicTrainingEffect      float64
	TrainingLoadPeak             float64
	AvgSpo2Pct                   int
	AvgRespirationRate           float64
	AvgStressLevel               int
	WorkoutRpe                   int
	WorkoutFeel                  int
	WorkoutFeelValid             bool // 0 is an entered value
	SessionRmssdMs               int
	AvgCoreTemperatureC          float64
	ThresholdPowerW              int
	MinHeartRateValid            bool
	AvgPowerValid                bool // set by an edit window only: 0 W is measured
	MaxPowerValid                bool
	TotalCaloriesValid           bool
	AerobicTrainingEffectValid   bool
	AnaerobicTrainingEffectValid bool
	TrainingLoadPeakValid        bool
	AvgSpo2PctValid              bool
	AvgRespirationRateValid      bool
	AvgStressLevelValid          bool
	SessionRmssdMsValid          bool
	AvgCoreTemperatureCValid     bool
	ThresholdPowerWValid         bool
	TimeInZoneData               []TimeInZoneData
	LapTimeInZones               map[string][]TimeInZoneData `json:"-"` // key = lap UUID
	SegmentLapTimeInZones        map[string][]TimeInZoneData `json:"-"` // key = segment lap UUID
	RecordingProfile             *RecordingProfile

	TSS   float64
	TRIMP float64

	Tags []string // existing tags on the activity (for enrichment merge)

	Visibility string // "private", "public", "followers" — empty means default ("private")

	Timezone string // IANA timezone string, e.g. "Europe/Berlin". Empty for indoor without GPS.

	IsIndoor             bool
	IsElectric           bool
	IsVirtual            bool
	IsCommute            bool
	IsManualEntry        bool
	SportConflictPending bool
	HasGPS               bool
	StartLat             float64
	StartLng             float64
	EndLat               float64
	EndLng               float64

	Streams          []StreamPoint
	RRIntervals      []uint16 // R-R intervals in ms (from FIT HRV messages)
	Sensors          []SensorRecord
	TrackPoints      []TrackPoint
	HasHighRateTrack bool // true only when TrackPoints includes sub-second vertices beyond 1 Hz streams

	// RecordingDevice is the primary recording device extracted from the FIT FileId message.
	// Transient — not persisted directly in ActivityData but handed to the device registry.
	RecordingDevice *DeviceUpsert

	// Title is the activity name embedded in the source file (e.g. GPX <metadata><name> or
	// <trk><name>, TCX <Activity><Id>). When non-empty, it is written to the title column on
	// import so it appears instead of the auto-generated title.
	// Transient — not persisted directly; applied via RunStage1 → fields["title"].
	Title string `json:"-"`

	// Description is the text of a connected service.
	Description string `json:"-"`

	// SportName is the name from the FIT Sport message (MesgNum 12), used as auto-title fallback.
	// Transient — not persisted directly.
	SportName string `json:"-"`

	// NumSessions is the number of sessions from the FIT Activity message (MesgNum 34).
	// Values > 1 indicate a multi-sport activity.
	NumSessions int

	// LocalTimestamp and LocalTimestampUTC are the two clocks from the same
	// FIT Activity message. Both are transient and only used for offset fallback.
	LocalTimestamp    time.Time `json:"-"`
	LocalTimestampUTC time.Time `json:"-"`

	// FileCreatorSWVersion is the software version from the FIT FileCreator message.
	// Transient — not persisted, used for debug/logging only.
	FileCreatorSWVersion int `json:"-"`

	// DeviceUtcOffset is the UTC offset in seconds from the DeviceSettings message.
	// Transient — not persisted directly, used as indoor timezone fallback.
	DeviceUtcOffset int32 `json:"-"`

	// DeviceTzOffsetQuarters is the timezone offset in 1/4-hour increments from DeviceSettings.
	// Transient — not persisted directly, used as indoor timezone fallback.
	DeviceTzOffsetQuarters int8 `json:"-"`

	Laps           []LapRecord
	Splits         []SplitRecord
	SplitSummaries []SplitSummaryRecord
	Lengths        []LengthRecord
	ClimbProEvents []ClimbProEventRecord

	// FIT SDK — New record collections (write-path only, not serialized directly)
	Events             []EventRecord        `json:"-"`
	Sets               []SetRecord          `json:"-"`
	Jumps              []JumpRecord         `json:"-"`
	HrData             []HrDataRecord       `json:"-"`
	SegmentLaps        []SegmentLapRecord   `json:"-"`
	Workout            *WorkoutRecord       `json:"-"`
	WorkoutSteps       []WorkoutStepRecord  `json:"-"`
	DeveloperFieldDefs []DeveloperFieldDef  `json:"-"`
	DeveloperApps      []DeveloperAppRecord `json:"-"`
	WorkoutID          *string              `json:"workout_id,omitempty"`

	// FIT SDK — Movement / Cycles
	TotalCycles       *int32   `json:"-"`
	TotalWorkJ        *int32   `json:"-"`
	TotalFatCalories  *int32   `json:"-"`
	MetabolicCalories *int32   `json:"-"`
	TotalMovingTimeS  *float64 `json:"-"`

	// FIT SDK — Swimming
	SwimStroke         *string  `json:"-"`
	PoolLengthM        *float64 `json:"-"`
	PoolLengthUnit     *string  `json:"-"`
	NumLengths         *int32   `json:"-"`
	NumActiveLengths   *int32   `json:"-"`
	AvgStrokeCount     *float64 `json:"-"`
	AvgStrokeDistanceM *float64 `json:"-"`
	StrokeCount        []int32  `json:"-"`
	ZoneCount          []int32  `json:"-"`

	// FIT SDK — Cadence Extended
	AvgFractionalCadence  *float64 `json:"-"`
	MaxFractionalCadence  *float64 `json:"-"`
	TotalFractionalCycles *float64 `json:"-"`

	// FIT SDK — Running Dynamics
	AvgVerticalOscillationMm *float64 `json:"-"`
	AvgStanceTimeMs          *float64 `json:"-"`
	AvgStanceTimePct         *float64 `json:"-"`
	AvgStanceTimeBalancePct  *float64 `json:"-"`
	AvgStepLengthMm          *float64 `json:"-"`
	AvgVerticalRatioPct      *float64 `json:"-"`

	// FIT SDK — Grade
	AvgGradePct    *float64 `json:"-"`
	AvgPosGradePct *float64 `json:"-"`
	AvgNegGradePct *float64 `json:"-"`
	MaxPosGradePct *float64 `json:"-"`
	MaxNegGradePct *float64 `json:"-"`

	// FIT SDK — Vertical Speed
	AvgPosVerticalSpeedMs *float64 `json:"-"`
	AvgNegVerticalSpeedMs *float64 `json:"-"`
	MaxPosVerticalSpeedMs *float64 `json:"-"`
	MaxNegVerticalSpeedMs *float64 `json:"-"`
	AvgVamMs              *float64 `json:"-"`

	// FIT SDK — Altitude Extended
	AvgAltitudeM            *float64 `json:"-"`
	TotalFractionalAscentM  *float64 `json:"-"`
	TotalFractionalDescentM *float64 `json:"-"`

	// FIT SDK — Pedal Analytics (15)
	AvgLeftTorqueEffectivenessPct  *float64 `json:"-"`
	AvgRightTorqueEffectivenessPct *float64 `json:"-"`
	AvgLeftPedalSmoothnessPct      *float64 `json:"-"`
	AvgRightPedalSmoothnessPct     *float64 `json:"-"`
	AvgCombinedPedalSmoothnessPct  *float64 `json:"-"`
	AvgLeftPcoMm                   *int16   `json:"-"`
	AvgRightPcoMm                  *int16   `json:"-"`
	AvgLeftPowerPhaseStartDeg      *float64 `json:"-"`
	AvgLeftPowerPhaseEndDeg        *float64 `json:"-"`
	AvgLeftPowerPhasePeakStartDeg  *float64 `json:"-"`
	AvgLeftPowerPhasePeakEndDeg    *float64 `json:"-"`
	AvgRightPowerPhaseStartDeg     *float64 `json:"-"`
	AvgRightPowerPhaseEndDeg       *float64 `json:"-"`
	AvgRightPowerPhasePeakStartDeg *float64 `json:"-"`
	AvgRightPowerPhasePeakEndDeg   *float64 `json:"-"`

	// FIT SDK — Power/Cadence by Position
	AvgPowerPositionW  []int32 `json:"-"`
	MaxPowerPositionW  []int32 `json:"-"`
	AvgCadencePosition []int16 `json:"-"`
	MaxCadencePosition []int16 `json:"-"`

	// FIT SDK — Standing/Sitting
	TimeStandingS *float64 `json:"-"`
	StandCount    *int32   `json:"-"`

	// FIT SDK — E-Bike
	AvgLevMotorPowerW        *int32   `json:"-"`
	MaxLevMotorPowerW        *int32   `json:"-"`
	LevBatteryConsumptionPct *float64 `json:"-"`

	// FIT SDK — MTB Grit/Flow
	TotalGrit *float64 `json:"-"`
	TotalFlow *float64 `json:"-"`
	AvgGrit   *float64 `json:"-"`
	AvgFlow   *float64 `json:"-"`

	// FIT SDK — Jumps
	JumpCount *int32 `json:"-"`

	// FIT SDK — Ball Sports
	MaxBallSpeedMs *float64 `json:"-"`
	AvgBallSpeedMs *float64 `json:"-"`
	PlayerScore    *int32   `json:"-"`
	OpponentScore  *int32   `json:"-"`
	OpponentName   *string  `json:"-"`

	// FIT SDK — Hemoglobin (arrays for multi-sensor)
	AvgTotalHemoglobinConc    []float64 `json:"-"`
	MinTotalHemoglobinConc    []float64 `json:"-"`
	MaxTotalHemoglobinConc    []float64 `json:"-"`
	AvgSaturatedHemoglobinPct []float64 `json:"-"`
	MinSaturatedHemoglobinPct []float64 `json:"-"`
	MaxSaturatedHemoglobinPct []float64 `json:"-"`

	// FIT SDK — Diving
	AvgDepthM        *float64 `json:"-"`
	MaxDepthM        *float64 `json:"-"`
	SurfaceIntervalS *int32   `json:"-"`
	DiveNumber       *int32   `json:"-"`
	StartCnsPct      *int16   `json:"-"`
	EndCnsPct        *int16   `json:"-"`
	StartN2Pct       *int32   `json:"-"`
	EndN2Pct         *int32   `json:"-"`
	O2ToxicityOtu    *int32   `json:"-"`

	// FIT SDK — Respiration / HRV Extended
	MaxRespirationRate *float64 `json:"-"`
	MinRespirationRate *float64 `json:"-"`
	SdrrHrvMs          *int16   `json:"-"`

	// FIT SDK — Temperature Extended
	MinCoreTemperatureC *float64 `json:"-"`
	MaxCoreTemperatureC *float64 `json:"-"`

	// FIT SDK — Misc
	AvgLapTimeS      *float64 `json:"-"`
	BestLapIndex     *int16   `json:"-"`
	NumLaps          *int32   `json:"-"`
	FirstLapIndex    *int32   `json:"-"`
	IntensityFactor  *float64 `json:"-"`
	LeftRightBalance *float64 `json:"-"`
	SportProfileName *string  `json:"-"`
	SportIndex       *int16   `json:"-"`
	NecLat           *float64 `json:"-"`
	NecLng           *float64 `json:"-"`
	SwcLat           *float64 `json:"-"`
	SwcLng           *float64 `json:"-"`

	// FIT SDK — VO2max (from max_met_data message)
	Vo2MaxMlKgMin     *float64 `json:"-"`
	Vo2MaxCalibrated  *bool    `json:"-"`
	Vo2MaxHrSource    *string  `json:"-"`
	Vo2MaxSpeedSource *string  `json:"-"`

	// Suunto — Training Load Metrics (from developer fields)
	SuuntoVO2max        *float64 `json:"-"`
	SuuntoPeakEPOC      *float64 `json:"-"`
	SuuntoRecoveryTimeH *float64 `json:"-"`

	// FIT SDK — GPS Metadata / Session GPS quality
	GpsAccuracyM int `json:"-"` // from session.GpsAccuracy (meters)

	// FIT SDK — Dive configuration (DiveSettings + DiveGas messages)
	DiveSettings *DiveSettings `json:"-"`
	DiveGases    []DiveGas     `json:"-"`
}

// TrackPoint is a GPS coordinate for PostGIS LineString construction.
type TrackPoint struct {
	Lat float64
	Lng float64
}

// DeveloperAppRecord holds extracted developer app info from FIT DeveloperDataId messages.
type DeveloperAppRecord struct {
	ApplicationID []byte
	AppName       string
	AppCategory   string
	SerialNumber  string // leer für fast alle; FORM: aus Stream-JSONB extrahiert
}

// SensorRecord holds extracted sensor info from FIT device_info messages.
type SensorRecord struct {
	DeviceIndex       int16
	SerialNumber      *int64
	AntDeviceNumber   *int32 // ANT+ device number (uint16 in FIT, nil if absent/invalid)
	SourceType        string // "antplus" or "bluetooth"
	AntplusDeviceType string
	AllDeviceTypes    []string
	Manufacturer      string
	ManufacturerID    int16
	GarminProduct     string
	GarminProductID   int32
	ProductName       string
	SoftwareVersion   float64
	HardwareVersion   int16
	BatteryStatus     string
	BatteryVoltage    float64
	DeviceUpsert      *DeviceUpsert `json:"-"` // Transient, nicht serialisiert
}

// SensorResponse is the API response for the sensors endpoint.
type SensorResponse struct {
	ID               string   `json:"id"`
	DeviceIndex      int16    `json:"device_index"`
	SourceType       string   `json:"source_type"`
	PrimaryType      string   `json:"primary_type"`
	PrimaryTypeLabel string   `json:"primary_type_label"`
	AllTypes         []string `json:"all_types"`
	Manufacturer     string   `json:"manufacturer,omitempty"`
	ProductName      string   `json:"product_name,omitempty"`
	SerialNumber     *int64   `json:"serial_number,omitempty"`
	SerialText       *string  `json:"serial_text,omitempty"` // Developer Apps: text (z.B. FORM)
	AntDeviceNumber  *int32   `json:"ant_device_number,omitempty"`
	SoftwareVersion  string   `json:"software_version,omitempty"`
	BatteryStatus    string   `json:"battery_status,omitempty"`
	DeviceID         *string  `json:"device_id,omitempty"`
}

// RecordingProfile keeps the original date even if an export trims the activity.
type RecordingProfile struct {
	UserProfileImport
	RecordedAt time.Time
	AgeYears   int
}

// UserProfileImport holds values ready to fill gaps in the account profile.
type UserProfileImport struct {
	Gender     string // "M" or "F", as in UserProfile
	BirthDate  time.Time
	HeightCm   int
	WeightKg   float32
	RestingHR  int
	LTHR       int
	FTP        int // cycling, and sports without a value of their own
	RunningFTP int
	MaxHR      int
}
