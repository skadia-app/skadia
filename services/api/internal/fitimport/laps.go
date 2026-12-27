package fitimport

import (
	"github.com/google/uuid"
	"github.com/muktihari/fit/kit/semicircles"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func ExtractLaps(laps []*mesgdef.Lap) []model.LapRecord {
	var result []model.LapRecord

	for i, l := range laps {
		rec := model.LapRecord{
			ID:           uuid.New().String(),
			MessageIndex: i,
			StartTime:    l.StartTime,
			EndTime:      l.Timestamp,
		}

		applyLapKind(&rec, l)
		applyLapTotals(&rec, l)
		applyLapSpeedAndAltitude(&rec, l)
		applyLapSensors(&rec, l)
		applyLapPosition(&rec, l)
		applyLapCycles(&rec, l)
		applyLapRunningDynamics(&rec, l)
		applyLapClimbing(&rec, l)
		applyLapTemperature(&rec, l)
		applyLapPedalAnalytics(&rec, l)
		applyLapRidingPosition(&rec, l)
		applyLapBike(&rec, l)
		applyLapHemoglobin(&rec, l)
		applyLapRespirationAndDepth(&rec, l)
		applyLapScoresAndReferences(&rec, l)

		result = append(result, rec)
	}

	return result
}

// applyLapKind sets trigger, sport, intensity and swim stroke of a lap.
func applyLapKind(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.LapTrigger = enumName(l.LapTrigger, typedef.LapTriggerInvalid)
	rec.Sport = enumName(l.Sport, typedef.SportInvalid)
	rec.SubSport = enumName(l.SubSport, typedef.SubSportInvalid)
	rec.Intensity = enumName(l.Intensity, typedef.IntensityInvalid)
	rec.SwimStroke = enumName(l.SwimStroke, typedef.SwimStrokeInvalid)
}

// applyLapTotals sets times, distance, ascent, calories, work and lengths of a
// lap.
func applyLapTotals(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.TotalElapsedTimeS = scaledValue(l.TotalElapsedTimeScaled())
	rec.HasTimer = l.TotalTimerTime != basetype.Uint32Invalid
	rec.TotalTimerTimeS = scaledValue(l.TotalTimerTimeScaled())
	rec.TotalMovingTimeS = scaledValue(l.TotalMovingTimeScaled())
	rec.TotalDistanceM = scaledValue(l.TotalDistanceScaled())
	rec.TotalAscentM = intValue(l.TotalAscent, basetype.Uint16Invalid)
	rec.TotalDescentM = intValue(l.TotalDescent, basetype.Uint16Invalid)
	rec.TotalFractionalAscentM = scaledPtr(l.TotalFractionalAscentScaled())
	rec.TotalFractionalDescentM = scaledPtr(l.TotalFractionalDescentScaled())
	rec.TotalCalories = intValue(l.TotalCalories, basetype.Uint16Invalid)
	rec.TotalFatCalories = intPtr[int32](l.TotalFatCalories, basetype.Uint16Invalid)
	rec.TotalWorkJ = intValue(l.TotalWork, basetype.Uint32Invalid)
	rec.NumLengths = intValue(l.NumLengths, basetype.Uint16Invalid)
	rec.NumActiveLengths = intValue(l.NumActiveLengths, basetype.Uint16Invalid)
}

// applyLapSpeedAndAltitude sets speed and altitude of a lap. Speed prefers the
// enhanced fields; altitude is read from them only.
func applyLapSpeedAndAltitude(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgSpeedMS = scaledValue(preferScaled(l.EnhancedAvgSpeedScaled(), l.AvgSpeedScaled()))
	rec.MaxSpeedMS = scaledValue(preferScaled(l.EnhancedMaxSpeedScaled(), l.MaxSpeedScaled()))
	rec.AvgAltitudeM = scaledValue(l.EnhancedAvgAltitudeScaled())
	rec.MaxAltitudeM = scaledValue(l.EnhancedMaxAltitudeScaled())
	rec.MinAltitudeM = scaledValue(l.EnhancedMinAltitudeScaled())
}

// applyLapSensors sets heart rate, cadence and power of a lap.
func applyLapSensors(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgHeartRate = intValue(l.AvgHeartRate, basetype.Uint8Invalid)
	rec.MaxHeartRate = intValue(l.MaxHeartRate, basetype.Uint8Invalid)
	rec.MinHeartRate = intValue(l.MinHeartRate, basetype.Uint8Invalid)
	rec.AvgCadence = intValue(l.AvgCadence, basetype.Uint8Invalid)
	rec.MaxCadence = intValue(l.MaxCadence, basetype.Uint8Invalid)
	rec.AvgPowerW = intValue(l.AvgPower, basetype.Uint16Invalid)
	rec.MaxPowerW = intValue(l.MaxPower, basetype.Uint16Invalid)
	rec.NormalizedPowerW = intValue(l.NormalizedPower, basetype.Uint16Invalid)
}

// applyLapPosition sets start, end and GPS accuracy of a lap.
func applyLapPosition(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.StartLat = scaledValue(semicircles.ToDegrees(l.StartPositionLat))
	rec.StartLng = scaledValue(semicircles.ToDegrees(l.StartPositionLong))
	rec.EndLat = scaledValue(semicircles.ToDegrees(l.EndPositionLat))
	rec.EndLng = scaledValue(semicircles.ToDegrees(l.EndPositionLong))
	rec.GpsAccuracyM = intPtr[int16](l.GpsAccuracy, basetype.Uint8Invalid)
}

// applyLapCycles sets cycles, strokes and fractional cadence of a lap.
func applyLapCycles(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.TotalCycles = detailInt[int32](l.TotalCycles, basetype.Uint32Invalid)
	rec.AvgStrokeDistanceM = scaledPtr(l.AvgStrokeDistanceScaled())
	rec.FirstLengthIndex = intPtr[int32](l.FirstLengthIndex, basetype.Uint16Invalid)
	rec.AvgFractionalCadence = scaledPtr(l.AvgFractionalCadenceScaled())
	rec.MaxFractionalCadence = scaledPtr(l.MaxFractionalCadenceScaled())
	rec.TotalFractionalCycles = scaledPtr(l.TotalFractionalCyclesScaled())
	rec.StrokeCount = widenInts[int32](l.StrokeCount)
	rec.ZoneCount = widenInts[int32](l.ZoneCount)
}

// applyLapRunningDynamics sets the running dynamics of a lap.
func applyLapRunningDynamics(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgVerticalOscillationMm = scaledPtr(l.AvgVerticalOscillationScaled())
	rec.AvgStanceTimeMs = scaledPtr(l.AvgStanceTimeScaled())
	rec.AvgStanceTimePct = scaledPtr(l.AvgStanceTimePercentScaled())
	rec.AvgStanceTimeBalancePct = scaledPtr(l.AvgStanceTimeBalanceScaled())
	rec.AvgStepLengthMm = scaledPtr(l.AvgStepLengthScaled())
	rec.AvgVerticalRatioPct = scaledPtr(l.AvgVerticalRatioScaled())
}

// applyLapClimbing sets grade, vertical speed and mean ascent speed of a lap.
func applyLapClimbing(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgGradePct = scaledPtr(l.AvgGradeScaled())
	rec.AvgPosGradePct = scaledPtr(l.AvgPosGradeScaled())
	rec.AvgNegGradePct = scaledPtr(l.AvgNegGradeScaled())
	rec.MaxPosGradePct = scaledPtr(l.MaxPosGradeScaled())
	rec.MaxNegGradePct = scaledPtr(l.MaxNegGradeScaled())
	rec.AvgPosVerticalSpeedMs = scaledPtr(l.AvgPosVerticalSpeedScaled())
	rec.AvgNegVerticalSpeedMs = scaledPtr(l.AvgNegVerticalSpeedScaled())
	rec.MaxPosVerticalSpeedMs = scaledPtr(l.MaxPosVerticalSpeedScaled())
	rec.MaxNegVerticalSpeedMs = scaledPtr(l.MaxNegVerticalSpeedScaled())
	rec.AvgVamMs = scaledPtr(l.AvgVamScaled())
}

// applyLapTemperature sets ambient and core temperature of a lap.
func applyLapTemperature(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgTemperatureC = intValue(l.AvgTemperature, basetype.Sint8Invalid)
	rec.MaxTemperatureC = intPtr[int16](l.MaxTemperature, basetype.Sint8Invalid)
	rec.MinTemperatureC = intPtr[int16](l.MinTemperature, basetype.Sint8Invalid)
	rec.AvgCoreTemperatureC = scaledPtr(l.AvgCoreTemperatureScaled())
	rec.MinCoreTemperatureC = scaledPtr(l.MinCoreTemperatureScaled())
	rec.MaxCoreTemperatureC = scaledPtr(l.MaxCoreTemperatureScaled())
}

// applyLapPedalAnalytics sets balance, torque effectiveness, pedal smoothness,
// platform center offset and power phases of a lap.
func applyLapPedalAnalytics(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.LeftRightBalance = balancePct(l.LeftRightBalance)
	rec.AvgLeftTorqueEffectivenessPct = scaledPtr(l.AvgLeftTorqueEffectivenessScaled())
	rec.AvgRightTorqueEffectivenessPct = scaledPtr(l.AvgRightTorqueEffectivenessScaled())
	rec.AvgLeftPedalSmoothnessPct = scaledPtr(l.AvgLeftPedalSmoothnessScaled())
	rec.AvgRightPedalSmoothnessPct = scaledPtr(l.AvgRightPedalSmoothnessScaled())
	rec.AvgCombinedPedalSmoothnessPct = scaledPtr(l.AvgCombinedPedalSmoothnessScaled())
	rec.AvgLeftPcoMm = intPtr[int16](l.AvgLeftPco, basetype.Sint8Invalid)
	rec.AvgRightPcoMm = intPtr[int16](l.AvgRightPco, basetype.Sint8Invalid)
	rec.AvgLeftPowerPhaseStartDeg, rec.AvgLeftPowerPhaseEndDeg = avgPowerPhase(l.AvgLeftPowerPhase)
	rec.AvgLeftPowerPhasePeakStartDeg, rec.AvgLeftPowerPhasePeakEndDeg = avgPowerPhase(l.AvgLeftPowerPhasePeak)
	rec.AvgRightPowerPhaseStartDeg, rec.AvgRightPowerPhaseEndDeg = avgPowerPhase(l.AvgRightPowerPhase)
	rec.AvgRightPowerPhasePeakStartDeg, rec.AvgRightPowerPhasePeakEndDeg = avgPowerPhase(l.AvgRightPowerPhasePeak)
}

// applyLapRidingPosition sets power and cadence by position and the standing
// share of a lap.
func applyLapRidingPosition(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgPowerPositionW = widenInts[int32](l.AvgPowerPosition)
	rec.MaxPowerPositionW = widenInts[int32](l.MaxPowerPosition)
	rec.AvgCadencePosition = widenInts[int16](l.AvgCadencePosition)
	rec.MaxCadencePosition = widenInts[int16](l.MaxCadencePosition)
	rec.TimeStandingS = scaledPtr(l.TimeStandingScaled())
	rec.StandCount = intPtr[int32](l.StandCount, basetype.Uint16Invalid)
}

// applyLapBike sets e-bike values, grit, flow and jumps of a lap.
func applyLapBike(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgLevMotorPowerW = intPtr[int32](l.AvgLevMotorPower, basetype.Uint16Invalid)
	rec.MaxLevMotorPowerW = intPtr[int32](l.MaxLevMotorPower, basetype.Uint16Invalid)
	rec.LevBatteryConsumptionPct = scaledPtr(l.LevBatteryConsumptionScaled())
	rec.TotalGrit = float32Ptr(l.TotalGrit)
	rec.TotalFlow = float32Ptr(l.TotalFlow)
	rec.AvgGrit = float32Ptr(l.AvgGrit)
	rec.AvgFlow = float32Ptr(l.AvgFlow)
	rec.JumpCount = intPtr[int32](l.JumpCount, basetype.Uint16Invalid)
}

// applyLapHemoglobin sets hemoglobin concentration and saturation of a lap,
// one element per sensor.
func applyLapHemoglobin(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgTotalHemoglobinConc = scaleInts(l.AvgTotalHemoglobinConc, 100)
	rec.MinTotalHemoglobinConc = scaleInts(l.MinTotalHemoglobinConc, 100)
	rec.MaxTotalHemoglobinConc = scaleInts(l.MaxTotalHemoglobinConc, 100)
	rec.AvgSaturatedHemoglobinPct = scaleInts(l.AvgSaturatedHemoglobinPercent, 10)
	rec.MinSaturatedHemoglobinPct = scaleInts(l.MinSaturatedHemoglobinPercent, 10)
	rec.MaxSaturatedHemoglobinPct = scaleInts(l.MaxSaturatedHemoglobinPercent, 10)
}

// applyLapRespirationAndDepth sets respiration rate, preferring the enhanced
// fields, and dive depth of a lap.
func applyLapRespirationAndDepth(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.AvgRespirationRate = scaledPtr(preferScaled(l.EnhancedAvgRespirationRateScaled(), uint8Float(l.AvgRespirationRate)))
	rec.MaxRespirationRate = scaledPtr(preferScaled(l.EnhancedMaxRespirationRateScaled(), uint8Float(l.MaxRespirationRate)))
	rec.AvgDepthM = scaledPtr(l.AvgDepthScaled())
	rec.MaxDepthM = scaledPtr(l.MaxDepthScaled())
}

// applyLapScoresAndReferences sets scores, repetition, workout step and event
// group of a lap.
func applyLapScoresAndReferences(rec *model.LapRecord, l *mesgdef.Lap) {
	rec.PlayerScore = intPtr[int32](l.PlayerScore, basetype.Uint16Invalid)
	rec.OpponentScore = intPtr[int32](l.OpponentScore, basetype.Uint16Invalid)
	rec.RepetitionNum = intPtr[int32](l.RepetitionNum, basetype.Uint16Invalid)
	rec.WktStepIndex = detailInt[int16](l.WktStepIndex, typedef.MessageIndexInvalid)
	rec.EventGroup = intPtr[int16](l.EventGroup, basetype.Uint8Invalid)
}
