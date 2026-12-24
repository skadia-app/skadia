package fitimport

import (
	"math"
	"strconv"
	"strings"

	"github.com/muktihari/fit/kit/scaleoffset"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const semicirclesToDegrees = 180.0 / 2147483648.0
const invalidSint32 = math.MaxInt32 // 0x7FFFFFFF

// devFieldKey identifies a developer field by its developer data index and field number.
type devFieldKey struct {
	devDataIndex uint8
	fieldNum     uint8
}

func ExtractStreams(records []*mesgdef.Record, fieldDescs []*mesgdef.FieldDescription) []model.StreamPoint {
	// Build lookup: (devDataIndex, fieldNum) → clear-text name and field description metadata.
	devFieldNames := make(map[devFieldKey]string, len(fieldDescs))
	devFieldDescs := make(map[devFieldKey]*mesgdef.FieldDescription, len(fieldDescs))
	for _, fd := range fieldDescs {
		if fd.DeveloperDataIndex == basetype.Uint8Invalid || fd.FieldDefinitionNumber == basetype.Uint8Invalid {
			continue
		}
		k := devFieldKey{fd.DeveloperDataIndex, fd.FieldDefinitionNumber}
		devFieldDescs[k] = fd
		if len(fd.FieldName) > 0 {
			name := strings.Join(fd.FieldName, "")
			if name != "" {
				devFieldNames[k] = name
			}
		}
	}

	streams := make([]model.StreamPoint, 0, len(records))

	for _, rec := range records {
		if rec.Timestamp.IsZero() {
			continue
		}

		sp := model.StreamPoint{
			Time: rec.Timestamp,
		}

		applyRecordPosition(&sp, rec)
		applyRecordMotion(&sp, rec, len(streams) == 0)
		applyRecordSensors(&sp, rec)
		applyRecordRunningDynamics(&sp, rec)
		applyRecordTerrainAndMovement(&sp, rec)

		// Time From Course (int32, Scale: 1000 → s)
		if rec.TimeFromCourse != basetype.Sint32Invalid {
			v := rec.TimeFromCourseScaled()
			sp.TimeFromCourseS = &v
		}

		// Activity Type (enum uint8)
		if rec.ActivityType != typedef.ActivityTypeInvalid {
			v := int16(rec.ActivityType)
			sp.ActivityType = &v
		}

		// Device Index (enum uint8)
		if rec.DeviceIndex != typedef.DeviceIndexInvalid {
			v := int16(rec.DeviceIndex)
			sp.DeviceIndex = &v
		}

		applyRecordExtendedRunningDynamics(&sp, rec)

		applyRecordPedalAnalytics(&sp, rec)

		// --- FIT SDK — Power Phase (fixed 2-element arrays → start/end columns) ---

		if phases := rec.LeftPowerPhaseScaled(); len(phases) >= 2 {
			if !math.IsNaN(phases[0]) {
				sp.LeftPowerPhaseStartDeg = &phases[0]
			}
			if !math.IsNaN(phases[1]) {
				sp.LeftPowerPhaseEndDeg = &phases[1]
			}
		}

		if phases := rec.LeftPowerPhasePeakScaled(); len(phases) >= 2 {
			if !math.IsNaN(phases[0]) {
				sp.LeftPowerPhasePeakStartDeg = &phases[0]
			}
			if !math.IsNaN(phases[1]) {
				sp.LeftPowerPhasePeakEndDeg = &phases[1]
			}
		}

		if phases := rec.RightPowerPhaseScaled(); len(phases) >= 2 {
			if !math.IsNaN(phases[0]) {
				sp.RightPowerPhaseStartDeg = &phases[0]
			}
			if !math.IsNaN(phases[1]) {
				sp.RightPowerPhaseEndDeg = &phases[1]
			}
		}

		if phases := rec.RightPowerPhasePeakScaled(); len(phases) >= 2 {
			if !math.IsNaN(phases[0]) {
				sp.RightPowerPhasePeakStartDeg = &phases[0]
			}
			if !math.IsNaN(phases[1]) {
				sp.RightPowerPhasePeakEndDeg = &phases[1]
			}
		}

		// --- FIT SDK — Hemoglobin / Muscle Oxygen ---

		// Total Hemoglobin Conc (uint16, Scale: 100 → g/dL)
		if rec.TotalHemoglobinConc != basetype.Uint16Invalid {
			v := rec.TotalHemoglobinConcScaled()
			sp.TotalHemoglobinConc = &v
		}
		if rec.TotalHemoglobinConcMin != basetype.Uint16Invalid {
			v := rec.TotalHemoglobinConcMinScaled()
			sp.TotalHemoglobinConcMin = &v
		}
		if rec.TotalHemoglobinConcMax != basetype.Uint16Invalid {
			v := rec.TotalHemoglobinConcMaxScaled()
			sp.TotalHemoglobinConcMax = &v
		}

		// Saturated Hemoglobin Percent (uint16, Scale: 10 → %)
		if rec.SaturatedHemoglobinPercent != basetype.Uint16Invalid {
			v := rec.SaturatedHemoglobinPercentScaled()
			sp.SaturatedHemoglobinPct = &v
		}
		if rec.SaturatedHemoglobinPercentMin != basetype.Uint16Invalid {
			v := rec.SaturatedHemoglobinPercentMinScaled()
			sp.SaturatedHemoglobinPctMin = &v
		}
		if rec.SaturatedHemoglobinPercentMax != basetype.Uint16Invalid {
			v := rec.SaturatedHemoglobinPercentMaxScaled()
			sp.SaturatedHemoglobinPctMax = &v
		}

		// --- FIT SDK — E-Bike ---

		// Motor Power (uint16, raw watts)
		if rec.MotorPower != basetype.Uint16Invalid {
			v := int32(rec.MotorPower)
			sp.MotorPowerW = &v
		}

		// E-Bike Travel Range (uint16, raw km)
		if rec.EbikeTravelRange != basetype.Uint16Invalid {
			v := int32(rec.EbikeTravelRange)
			sp.EbikeTravelRangeKm = &v
		}

		// E-Bike Battery Level (uint8, raw %)
		if rec.EbikeBatteryLevel != basetype.Uint8Invalid {
			v := int16(rec.EbikeBatteryLevel)
			sp.EbikeBatteryLevelPct = &v
		}

		// E-Bike Assist Mode (uint8, raw)
		if rec.EbikeAssistMode != basetype.Uint8Invalid {
			v := int16(rec.EbikeAssistMode)
			sp.EbikeAssistMode = &v
		}

		// E-Bike Assist Level Percent (uint8, raw %)
		if rec.EbikeAssistLevelPercent != basetype.Uint8Invalid {
			v := int16(rec.EbikeAssistLevelPercent)
			sp.EbikeAssistLevelPct = &v
		}

		// --- FIT SDK — Health / Stress ---

		// rec.RespirationRate is seconds per breath in FIT record messages;
		// keep the breaths/min stream fields sourced from enhanced/current
		// record values instead of silently changing units.

		// Core Temperature (uint16, Scale: 100 → °C)
		if rec.CoreTemperature != basetype.Uint16Invalid {
			v := rec.CoreTemperatureScaled()
			sp.CoreTemperatureC = &v
		}

		// Enhanced Respiration Rate (uint16, Scale: 100 → breaths/min)
		if rec.EnhancedRespirationRate != basetype.Uint16Invalid {
			v := rec.EnhancedRespirationRateScaled()
			sp.EnhancedRespirationRate = &v
		}

		// Current Stress (uint16, Scale: 100)
		if rec.CurrentStress != basetype.Uint16Invalid {
			v := rec.CurrentStressScaled()
			sp.CurrentStress = &v
		}

		// Battery SOC (uint8, Scale: 2 → %)
		if rec.BatterySoc != basetype.Uint8Invalid {
			v := rec.BatterySocScaled()
			sp.BatterySocPct = &v
		}

		// --- FIT SDK — MTB Metrics ---

		// Grit (float32)
		if math.Float32bits(rec.Grit) != basetype.Float32Invalid {
			v := float64(rec.Grit)
			sp.Grit = &v
		}

		// Flow (float32)
		if math.Float32bits(rec.Flow) != basetype.Float32Invalid {
			v := float64(rec.Flow)
			sp.Flow = &v
		}

		// --- FIT SDK — Racket / Ball Sports ---

		// Stroke Type (enum uint8)
		if rec.StrokeType != typedef.StrokeTypeInvalid {
			v := int16(rec.StrokeType)
			sp.StrokeType = &v
		}

		// Zone (uint8, raw)
		if rec.Zone != basetype.Uint8Invalid {
			v := int16(rec.Zone)
			sp.Zone = &v
		}

		// Ball Speed (uint16, Scale: 100 → m/s)
		if rec.BallSpeed != basetype.Uint16Invalid {
			v := rec.BallSpeedScaled()
			sp.BallSpeedMs = &v
		}

		// --- FIT SDK — Diving ---

		// Depth (uint32, Scale: 1000 → m)
		if rec.Depth != basetype.Uint32Invalid {
			v := rec.DepthScaled()
			sp.DepthM = &v
		}

		// Next Stop Depth (uint32, Scale: 1000 → m)
		if rec.NextStopDepth != basetype.Uint32Invalid {
			v := rec.NextStopDepthScaled()
			sp.NextStopDepthM = &v
		}

		// Next Stop Time (uint32, raw s)
		if rec.NextStopTime != basetype.Uint32Invalid {
			v := int32(rec.NextStopTime)
			sp.NextStopTimeS = &v
		}

		// Time To Surface (uint32, raw s)
		if rec.TimeToSurface != basetype.Uint32Invalid {
			v := int32(rec.TimeToSurface)
			sp.TimeToSurfaceS = &v
		}

		// NDL Time (uint32, raw s)
		if rec.NdlTime != basetype.Uint32Invalid {
			v := int32(rec.NdlTime)
			sp.NdlTimeS = &v
		}

		// CNS Load (uint8, raw %)
		if rec.CnsLoad != basetype.Uint8Invalid {
			v := int16(rec.CnsLoad)
			sp.CnsLoadPct = &v
		}

		// N2 Load (uint16, raw %)
		if rec.N2Load != basetype.Uint16Invalid {
			v := int32(rec.N2Load)
			sp.N2LoadPct = &v
		}

		// Air Time Remaining (uint32, raw s)
		if rec.AirTimeRemaining != basetype.Uint32Invalid {
			v := int32(rec.AirTimeRemaining)
			sp.AirTimeRemainingS = &v
		}

		// Pressure SAC (uint16, Scale: 100 → bar/min)
		if rec.PressureSac != basetype.Uint16Invalid {
			v := rec.PressureSacScaled()
			sp.PressureSac = &v
		}

		// Volume SAC (uint16, Scale: 100 → L/min)
		if rec.VolumeSac != basetype.Uint16Invalid {
			v := rec.VolumeSacScaled()
			sp.VolumeSac = &v
		}

		// RMV (uint16, Scale: 100 → L/min)
		if rec.Rmv != basetype.Uint16Invalid {
			v := rec.RmvScaled()
			sp.Rmv = &v
		}

		// PO2 (uint8, Scale: 100 → %)
		if rec.Po2 != basetype.Uint8Invalid {
			v := rec.Po2Scaled()
			sp.Po2 = &v
		}

		// --- FIT SDK — Developer Fields ---
		// Use FieldDescription lookup for clear-text keys; fall back to numeric string.
		if len(rec.DeveloperFields) > 0 {
			devFields := make(map[string]any, len(rec.DeveloperFields))
			for _, df := range rec.DeveloperFields {
				k := devFieldKey{df.DeveloperDataIndex, df.Num}
				key := strconv.Itoa(int(df.Num))
				if name, ok := devFieldNames[k]; ok {
					key = name
				}
				if key == model.DeveloperFieldsFormatKey {
					continue // reserved for the stored value format
				}
				// Promote known developer fields to dedicated columns. They are
				// derived from the raw value so sentinels stay recognizable
				// after Scale and Offset are applied.
				switch key {
				case "running_smoothness":
					sp.RunningSmoothnessPct = devFieldFloat64(df.Value, devFieldDescs[k])
				case "glucose":
					sp.GlucoseMgDl = devFieldFloat64(df.Value, devFieldDescs[k])
				case "radar_current":
					sp.RadarVehicleCount = devFieldInt16(df.Value, devFieldDescs[k])
				case "radar_total":
					sp.RadarTotalCount = devFieldInt16(df.Value, devFieldDescs[k])
				case "radar_ranges":
					sp.RadarNearestRangeM = radarNearestRangeM(df.Value, devFieldDescs[k])
				}
				val, ok := extractDevFieldValue(df.Value, devFieldDescs[k])
				if !ok {
					continue
				}
				// Sanitize NaN/Inf — JSONB cannot encode IEEE 754 special values
				switch v := val.(type) {
				case float64:
					if math.IsNaN(v) || math.IsInf(v, 0) {
						continue // skip this field
					}
				case float32:
					if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
						continue
					}
				}
				devFields[key] = val
			}
			if len(devFields) > 0 {
				sp.DeveloperFields = devFields
				sp.DeveloperFieldsFormat = model.DeveloperFieldsFormatScaled
			}
		}

		// Helper: extract uint8 percentage (0-100) from UnknownField
		extractStaminaPct := func(uf proto.Field) *int16 {
			raw := uf.Value.Any()
			if raw == nil {
				return nil
			}
			switch v := raw.(type) {
			case uint8:
				if v != 0xFF && v <= 100 {
					val := int16(v)
					return &val
				}
			case int8:
				if v >= 0 && v <= 100 {
					val := int16(v)
					return &val
				}
			}
			return nil
		}

		// Garmin undokumentierte Record-Felder (nicht im FIT-Profil)
		for _, uf := range rec.UnknownFields {
			switch uf.Num {
			case 137: // PotentialStamina (0-100%)
				sp.PotentialStamina = extractStaminaPct(uf)
			case 138: // Stamina (0-100%)
				sp.Stamina = extractStaminaPct(uf)
			case 140: // Grade-Adjusted Speed (uint32, scale 1000 → m/s)
				if raw := uf.Value.Any(); raw != nil {
					if v, ok := raw.(uint32); ok && v != 0xFFFFFFFF && v > 0 {
						gap := float64(v) / 1000.0
						sp.GapSpeedMS = &gap
					}
				}
			}
		}

		streams = append(streams, sp)
	}

	consolidated := activityutil.ConsolidateParsedStreams(streams, activityutil.ConflictLastNonNil)
	return activityutil.FillMissingDistanceAndSpeed(activityutil.FixDistanceResets(consolidated.Points))
}

// applyRecordPosition sets the GPS position of a record.
func applyRecordPosition(sp *model.StreamPoint, rec *mesgdef.Record) {
	// GPS coordinates (semicircles → degrees)
	if rec.PositionLat != invalidSint32 && rec.PositionLong != invalidSint32 {
		lat := float64(rec.PositionLat) * semicirclesToDegrees
		lng := float64(rec.PositionLong) * semicirclesToDegrees
		if activityutil.IsValidGPSCoord(lat, lng) {
			sp.Lat = &lat
			sp.Lng = &lng
		}
	}
}

// applyRecordMotion sets altitude, speed and distance of a record. first
// marks the first kept record of the stream.
func applyRecordMotion(sp *model.StreamPoint, rec *mesgdef.Record, first bool) {
	// Altitude (EnhancedAltitude: uint32, Scale: 5, Offset: 500)
	if rec.EnhancedAltitude != 0xFFFFFFFF && rec.EnhancedAltitude != 0 {
		alt := float64(rec.EnhancedAltitude)/5.0 - 500.0
		sp.AltitudeM = &alt
	} else if rec.Altitude != 0xFFFF {
		alt := float64(rec.Altitude)/5.0 - 500.0
		if alt > -500 && alt < 10000 {
			sp.AltitudeM = &alt
		}
	}

	// Speed (EnhancedSpeed: uint32, Scale: 1000)
	if rec.EnhancedSpeed != 0xFFFFFFFF && rec.EnhancedSpeed != 0 {
		spd := float64(rec.EnhancedSpeed) / 1000.0
		sp.SpeedMS = &spd
	} else if rec.Speed != 0xFFFF {
		spd := float64(rec.Speed) / 1000.0
		sp.SpeedMS = &spd
	}

	// Distance (uint32, Scale: 100)
	// An explicit starting zero anchors the first distance interval.
	if rec.Distance != 0xFFFFFFFF && (rec.Distance != 0 || first) {
		dist := float64(rec.Distance) / 100.0
		sp.DistanceM = &dist
	}
}

// applyRecordSensors sets heart rate, power, cadence, temperature and
// left/right balance of a record.
func applyRecordSensors(sp *model.StreamPoint, rec *mesgdef.Record) {
	// Heart rate
	if rec.HeartRate != 0xFF && rec.HeartRate != 0 {
		hr := int16(rec.HeartRate)
		sp.HeartRate = &hr
	}

	// Power. Zero is a measurement: freewheeling counts in averages.
	// The upper half of the range is no plausible power; its top is the
	// marker for an invalid value.
	if rec.Power <= math.MaxInt16 {
		pw := int16(rec.Power)
		sp.PowerW = &pw
	}

	// Cadence. Zero is a measurement: coasting or standing still.
	if rec.Cadence != basetype.Uint8Invalid {
		cad := int16(rec.Cadence)
		sp.Cadence = &cad
	}

	// Temperature
	if rec.Temperature != 0x7F {
		temp := int16(rec.Temperature)
		sp.TemperatureC = &temp
	}

	// Left/Right Balance — mask out the "left" bit (bit 7); value 0–100 = left%
	if uint8(rec.LeftRightBalance) != 0xFF {
		lrb := int16(uint8(rec.LeftRightBalance) & 0x7F)
		sp.LeftRightBalance = &lrb
	}
}

// applyRecordRunningDynamics sets ground contact time, vertical oscillation
// and stance time percent of a record.
func applyRecordRunningDynamics(sp *model.StreamPoint, rec *mesgdef.Record) {
	// Running Dynamics — Ground Contact Time (StanceTime: uint16, Scale: 10, Units: ms)
	if rec.StanceTime != 0xFFFF && rec.StanceTime != 0 {
		gct := int16(rec.StanceTimeScaled()) // ms
		sp.GroundContactTimeMs = &gct
	}

	// Running Dynamics — Vertical Oscillation (uint16, Scale: 10, Units: mm)
	if rec.VerticalOscillation != 0xFFFF && rec.VerticalOscillation != 0 {
		vo := int16(rec.VerticalOscillationScaled()) // mm
		sp.VerticalOscillationMm = &vo
	}

	// Running Dynamics — Stance Time Percent (uint16, Scale: 100, Units: %)
	if rec.StanceTimePercent != 0xFFFF && rec.StanceTimePercent != 0 {
		stp := float32(rec.StanceTimePercentScaled()) // %
		sp.StanceTimePercent = &stp
	}
}

// applyRecordTerrainAndMovement sets grade, vertical speed, GPS accuracy,
// calories, resistance, total cycles, accumulated power, absolute pressure
// and ascent rate of a record.
func applyRecordTerrainAndMovement(sp *model.StreamPoint, rec *mesgdef.Record) {
	// Grade (int16, Scale: 100 → %)
	// Note: Some newer devices (e.g. Fenix 8) omit grade from Record messages entirely.
	// They compute GAP internally (field 140) but don't expose the raw grade.
	if rec.Grade != basetype.Sint16Invalid {
		v := rec.GradeScaled()
		sp.GradePct = &v
	}

	// Vertical Speed (int16, Scale: 1000 → m/s)
	if rec.VerticalSpeed != basetype.Sint16Invalid {
		v := rec.VerticalSpeedScaled()
		sp.VerticalSpeedMs = &v
	}

	// GPS Accuracy (uint8, raw m)
	if rec.GpsAccuracy != basetype.Uint8Invalid {
		v := int16(rec.GpsAccuracy)
		sp.GpsAccuracyM = &v
	}

	// Calories (uint16, raw kcal)
	if rec.Calories != basetype.Uint16Invalid {
		v := int32(rec.Calories)
		sp.Calories = &v
	}

	// Resistance (uint8, raw 0-254)
	if rec.Resistance != basetype.Uint8Invalid {
		v := int16(rec.Resistance)
		sp.Resistance = &v
	}

	// Total Cycles (uint32, raw)
	if rec.TotalCycles != basetype.Uint32Invalid {
		v := int32(rec.TotalCycles)
		sp.TotalCycles = &v
	}

	// Accumulated Power (uint32, raw watts)
	if rec.AccumulatedPower != basetype.Uint32Invalid {
		v := int32(rec.AccumulatedPower)
		sp.AccumulatedPowerW = &v
	}

	// Absolute Pressure (uint32, raw Pa)
	if rec.AbsolutePressure != basetype.Uint32Invalid {
		v := int32(rec.AbsolutePressure)
		sp.AbsolutePressurePa = &v
	}

	// Ascent Rate (int32, Scale: 1000 → m/s)
	if rec.AscentRate != basetype.Sint32Invalid {
		v := rec.AscentRateScaled()
		sp.AscentRateMs = &v
	}
}

// applyRecordExtendedRunningDynamics sets step length, vertical ratio, stance
// time balance, cycle length and fractional cadence of a record.
func applyRecordExtendedRunningDynamics(sp *model.StreamPoint, rec *mesgdef.Record) {
	// Step Length (uint16, Scale: 10 → mm, REAL because fractional)
	if rec.StepLength != basetype.Uint16Invalid {
		v := rec.StepLengthScaled()
		sp.StepLengthMm = &v
	}

	// Vertical Ratio (uint16, Scale: 100 → %)
	if rec.VerticalRatio != basetype.Uint16Invalid {
		v := rec.VerticalRatioScaled()
		sp.VerticalRatioPct = &v
	}

	// Stance Time Balance (uint16, Scale: 100 → %)
	if rec.StanceTimeBalance != basetype.Uint16Invalid {
		v := rec.StanceTimeBalanceScaled()
		sp.StanceTimeBalancePct = &v
	}

	// Cycle Length — prefer CycleLength16 (uint16, Scale: 100 → m) over CycleLength (uint8, Scale: 100 → m)
	if rec.CycleLength16 != basetype.Uint16Invalid {
		v := rec.CycleLength16Scaled()
		sp.CycleLengthM = &v
	} else if rec.CycleLength != basetype.Uint8Invalid {
		v := rec.CycleLengthScaled()
		sp.CycleLengthM = &v
	}

	// Fractional Cadence (uint8, Scale: 128 → rpm)
	if rec.FractionalCadence != basetype.Uint8Invalid {
		v := rec.FractionalCadenceScaled()
		sp.FractionalCadence = &v
	}
}

// applyRecordPedalAnalytics sets torque effectiveness, pedal smoothness and
// platform center offset of a record.
func applyRecordPedalAnalytics(sp *model.StreamPoint, rec *mesgdef.Record) {
	// Left Torque Effectiveness (uint8, Scale: 2 → %)
	if rec.LeftTorqueEffectiveness != basetype.Uint8Invalid {
		v := rec.LeftTorqueEffectivenessScaled()
		sp.LeftTorqueEffectivenessPct = &v
	}

	// Right Torque Effectiveness (uint8, Scale: 2 → %)
	if rec.RightTorqueEffectiveness != basetype.Uint8Invalid {
		v := rec.RightTorqueEffectivenessScaled()
		sp.RightTorqueEffectivenessPct = &v
	}

	// Left Pedal Smoothness (uint8, Scale: 2 → %)
	if rec.LeftPedalSmoothness != basetype.Uint8Invalid {
		v := rec.LeftPedalSmoothnessScaled()
		sp.LeftPedalSmoothnessPct = &v
	}

	// Right Pedal Smoothness (uint8, Scale: 2 → %)
	if rec.RightPedalSmoothness != basetype.Uint8Invalid {
		v := rec.RightPedalSmoothnessScaled()
		sp.RightPedalSmoothnessPct = &v
	}

	// Combined Pedal Smoothness (uint8, Scale: 2 → %)
	if rec.CombinedPedalSmoothness != basetype.Uint8Invalid {
		v := rec.CombinedPedalSmoothnessScaled()
		sp.CombinedPedalSmoothnessPct = &v
	}

	// Left PCO (int8, raw mm)
	if rec.LeftPco != basetype.Sint8Invalid {
		v := int16(rec.LeftPco)
		sp.LeftPcoMm = &v
	}

	// Right PCO (int8, raw mm)
	if rec.RightPco != basetype.Sint8Invalid {
		v := int16(rec.RightPco)
		sp.RightPcoMm = &v
	}
}

// DevFieldNumber returns a scalar numeric developer field value as it is
// stored: Scale and Offset are applied to integer values as in
// extractDevFieldValue, while invalid sentinels, non-finite values, arrays and
// non-numeric values yield ok=false.
func DevFieldNumber(val proto.Value, fd *mesgdef.FieldDescription) (float64, bool) {
	switch val.Type() {
	case proto.TypeInt8, proto.TypeUint8,
		proto.TypeInt16, proto.TypeUint16,
		proto.TypeInt32, proto.TypeUint32,
		proto.TypeInt64, proto.TypeUint64,
		proto.TypeFloat32, proto.TypeFloat64:
	default:
		return 0, false
	}
	if fd != nil && fd.FitBaseTypeId.Valid() && val.Align(fd.FitBaseTypeId) && !val.Valid(fd.FitBaseTypeId) {
		return 0, false
	}
	f, ok := activityutil.DeveloperFieldNumber(val.Any())
	if !ok {
		return 0, false
	}
	if isIntegerValueType(val.Type()) {
		scale, offset := devFieldScaleOffset(fd)
		f = f/scale - offset
	}
	return f, true
}

// devFieldFloat64 returns a promoted developer field value for a float column.
func devFieldFloat64(val proto.Value, fd *mesgdef.FieldDescription) *float64 {
	f, ok := DevFieldNumber(val, fd)
	if !ok {
		return nil
	}
	return &f
}

// devFieldInt16 returns a promoted developer field value for a SMALLINT
// column, rounded to the nearest integer; values outside int16 yield nil.
func devFieldInt16(val proto.Value, fd *mesgdef.FieldDescription) *int16 {
	f, ok := DevFieldNumber(val, fd)
	if !ok {
		return nil
	}
	r := math.Round(f)
	if r < math.MinInt16 || r > math.MaxInt16 {
		return nil
	}
	v := int16(r)
	return &v
}

// extractDevFieldValue returns the decoded developer field value, applying FIT
// Scale and Offset from the FieldDescription when defined for integer fields
// (formula: raw / scale - offset). Returns ok=false when a scaled integer field
// holds its FIT invalid sentinel (e.g. 0xFFFF for uint16).
func extractDevFieldValue(val proto.Value, fd *mesgdef.FieldDescription) (any, bool) {
	scale, offset := devFieldScaleOffset(fd)
	if scale == 1.0 && offset == 0.0 {
		return val.Any(), true
	}

	// FIT spec applies scale/offset to integer (binary) fields only.
	if !isIntegerValueType(val.Type()) {
		return val.Any(), true
	}
	if fd.FitBaseTypeId.Valid() && val.Align(fd.FitBaseTypeId) && !val.Valid(fd.FitBaseTypeId) {
		return nil, false
	}
	return scaleoffset.ApplyValue(val, scale, offset).Any(), true
}

// devFieldScaleOffset returns the effective Scale and Offset of a developer
// field description; a missing description, an invalid or zero Scale, and an
// invalid Offset mean no scaling.
func devFieldScaleOffset(fd *mesgdef.FieldDescription) (scale, offset float64) {
	scale, offset = 1.0, 0.0
	if fd == nil {
		return scale, offset
	}
	if fd.Scale != basetype.Uint8Invalid && fd.Scale != 0 {
		scale = float64(fd.Scale)
	}
	if fd.Offset != basetype.Sint8Invalid {
		offset = float64(fd.Offset)
	}
	return scale, offset
}

// isIntegerValueType reports whether t holds integer values, scalar or slice.
func isIntegerValueType(t proto.Type) bool {
	switch t {
	case proto.TypeInt8, proto.TypeUint8,
		proto.TypeInt16, proto.TypeUint16,
		proto.TypeInt32, proto.TypeUint32,
		proto.TypeInt64, proto.TypeUint64,
		proto.TypeSliceInt8, proto.TypeSliceUint8,
		proto.TypeSliceInt16, proto.TypeSliceUint16,
		proto.TypeSliceInt32, proto.TypeSliceUint32,
		proto.TypeSliceInt64, proto.TypeSliceUint64:
		return true
	}
	return false
}

// radarNearestRangeM returns the nearest radar target range in meters from a
// radar_ranges developer field: the first element that is not the base type's
// invalid sentinel and, after Scale and Offset, is not negative (-1 marks an
// empty slot). Integer elements are scaled like extractDevFieldValue scales
// them; results are rounded to whole meters and must fit an int16.
func radarNearestRangeM(val proto.Value, fd *mesgdef.FieldDescription) *int16 {
	scale, offset := devFieldScaleOffset(fd)
	scaled := isIntegerValueType(val.Type()) && (scale != 1.0 || offset != 0.0)
	for _, elem := range devFieldElements(val) {
		if fd != nil && fd.FitBaseTypeId.Valid() && elem.Align(fd.FitBaseTypeId) && !elem.Valid(fd.FitBaseTypeId) {
			continue
		}
		f, ok := activityutil.DeveloperFieldNumber(elem.Any())
		if !ok {
			continue
		}
		if scaled {
			f = f/scale - offset
		}
		if f < 0 {
			continue
		}
		r := math.Round(f)
		if r > math.MaxInt16 {
			continue
		}
		v := int16(r)
		return &v
	}
	return nil
}

// devFieldElements splits a numeric developer field value into scalar values;
// a scalar value yields itself.
func devFieldElements(val proto.Value) []proto.Value {
	var out []proto.Value
	switch val.Type() {
	case proto.TypeSliceInt8:
		for _, x := range val.SliceInt8() {
			out = append(out, proto.Int8(x))
		}
	case proto.TypeSliceUint8:
		for _, x := range val.SliceUint8() {
			out = append(out, proto.Uint8(x))
		}
	case proto.TypeSliceInt16:
		for _, x := range val.SliceInt16() {
			out = append(out, proto.Int16(x))
		}
	case proto.TypeSliceUint16:
		for _, x := range val.SliceUint16() {
			out = append(out, proto.Uint16(x))
		}
	case proto.TypeSliceInt32:
		for _, x := range val.SliceInt32() {
			out = append(out, proto.Int32(x))
		}
	case proto.TypeSliceUint32:
		for _, x := range val.SliceUint32() {
			out = append(out, proto.Uint32(x))
		}
	case proto.TypeSliceInt64:
		for _, x := range val.SliceInt64() {
			out = append(out, proto.Int64(x))
		}
	case proto.TypeSliceUint64:
		for _, x := range val.SliceUint64() {
			out = append(out, proto.Uint64(x))
		}
	case proto.TypeSliceFloat32:
		for _, x := range val.SliceFloat32() {
			out = append(out, proto.Float32(x))
		}
	case proto.TypeSliceFloat64:
		for _, x := range val.SliceFloat64() {
			out = append(out, proto.Float64(x))
		}
	default:
		if val.Type() != proto.TypeInvalid {
			out = append(out, val)
		}
	}
	return out
}
