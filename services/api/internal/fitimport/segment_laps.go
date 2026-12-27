package fitimport

import (
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/kit/semicircles"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func ExtractSegmentLaps(laps []*mesgdef.SegmentLap) []model.SegmentLapRecord {
	var result []model.SegmentLapRecord

	for _, l := range laps {
		rec := model.SegmentLapRecord{
			ID:           uuid.New().String(),
			MessageIndex: int16(l.MessageIndex),
		}

		applySegmentLapIdentity(&rec, l)
		applySegmentLapKind(&rec, l)
		applySegmentLapPosition(&rec, l)
		applySegmentLapTotals(&rec, l)
		applySegmentLapSpeedAndAltitude(&rec, l)
		applySegmentLapSensors(&rec, l)
		applySegmentLapClimbing(&rec, l)
		applySegmentLapPedalAnalytics(&rec, l)
		applySegmentLapRidingPosition(&rec, l)
		applySegmentLapBike(&rec, l)

		result = append(result, rec)
	}

	return result
}

// applySegmentLapIdentity sets times, name, UUID and status of a segment lap.
func applySegmentLapIdentity(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.Timestamp = timePtr(l.Timestamp)
	rec.StartTime = timePtr(l.StartTime)
	if l.Name != basetype.StringInvalid {
		rec.Name = &l.Name
	}
	if l.Uuid != basetype.StringInvalid {
		rec.UUID = &l.Uuid
	}
	rec.Status = intPtr[int16](l.Status, typedef.SegmentLapStatusInvalid)
	rec.Manufacturer = detailInt[int16](l.Manufacturer, typedef.ManufacturerInvalid)
	rec.RepetitionNum = intPtr[int32](l.RepetitionNum, basetype.Uint16Invalid)
	rec.WktStepIndex = detailInt[int16](l.WktStepIndex, typedef.MessageIndexInvalid)
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return new(t)
}

// applySegmentLapKind sets sport and event of a segment lap.
func applySegmentLapKind(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.Sport = intPtr[int16](l.Sport, typedef.SportInvalid)
	rec.SubSport = intPtr[int16](l.SubSport, typedef.SubSportInvalid)
	rec.Event = intPtr[int16](l.Event, typedef.EventInvalid)
	rec.EventType = intPtr[int16](l.EventType, typedef.EventTypeInvalid)
	rec.EventGroup = intPtr[int16](l.EventGroup, basetype.Uint8Invalid)
	rec.SportEvent = intPtr[int16](l.SportEvent, typedef.SportEventInvalid)
}

// applySegmentLapPosition sets start, end, bounding box and GPS accuracy of a
// segment lap.
func applySegmentLapPosition(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.StartLat = scaledPtr(semicircles.ToDegrees(l.StartPositionLat))
	rec.StartLng = scaledPtr(semicircles.ToDegrees(l.StartPositionLong))
	rec.EndLat = scaledPtr(semicircles.ToDegrees(l.EndPositionLat))
	rec.EndLng = scaledPtr(semicircles.ToDegrees(l.EndPositionLong))
	rec.NecLat = scaledPtr(semicircles.ToDegrees(l.NecLat))
	rec.NecLng = scaledPtr(semicircles.ToDegrees(l.NecLong))
	rec.SwcLat = scaledPtr(semicircles.ToDegrees(l.SwcLat))
	rec.SwcLng = scaledPtr(semicircles.ToDegrees(l.SwcLong))
	rec.GpsAccuracyM = intPtr[int16](l.GpsAccuracy, basetype.Uint8Invalid)
}

// applySegmentLapTotals sets times, distance, ascent, cycles, work and
// calories of a segment lap.
func applySegmentLapTotals(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.TotalElapsedTimeS = scaledPtr(l.TotalElapsedTimeScaled())
	rec.TotalTimerTimeS = scaledPtr(l.TotalTimerTimeScaled())
	rec.TotalMovingTimeS = scaledPtr(l.TotalMovingTimeScaled())
	rec.ActiveTimeS = scaledPtr(l.ActiveTimeScaled())
	rec.TotalDistanceM = scaledPtr(l.TotalDistanceScaled())
	rec.TotalAscentM = intPtr[int32](l.TotalAscent, basetype.Uint16Invalid)
	rec.TotalDescentM = intPtr[int32](l.TotalDescent, basetype.Uint16Invalid)
	rec.TotalFractionalAscentM = scaledPtr(l.TotalFractionalAscentScaled())
	rec.TotalFractionalDescentM = scaledPtr(l.TotalFractionalDescentScaled())
	rec.TotalCycles = detailInt[int32](l.TotalCycles, basetype.Uint32Invalid)
	rec.TotalWorkJ = detailInt[int32](l.TotalWork, basetype.Uint32Invalid)
	rec.TotalCalories = intPtr[int32](l.TotalCalories, basetype.Uint16Invalid)
	rec.TotalFatCalories = intPtr[int32](l.TotalFatCalories, basetype.Uint16Invalid)
}

// applySegmentLapSpeedAndAltitude sets speed and altitude of a segment lap.
// Altitude is read from the enhanced fields only.
func applySegmentLapSpeedAndAltitude(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.AvgSpeedMs = scaledPtr(l.AvgSpeedScaled())
	rec.MaxSpeedMs = scaledPtr(l.MaxSpeedScaled())
	rec.AvgAltitudeM = scaledPtr(l.EnhancedAvgAltitudeScaled())
	rec.MaxAltitudeM = scaledPtr(l.EnhancedMaxAltitudeScaled())
	rec.MinAltitudeM = scaledPtr(l.EnhancedMinAltitudeScaled())
}

// applySegmentLapSensors sets heart rate, cadence, power and temperature of a
// segment lap.
func applySegmentLapSensors(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.AvgHeartRate = intPtr[int16](l.AvgHeartRate, basetype.Uint8Invalid)
	rec.MaxHeartRate = intPtr[int16](l.MaxHeartRate, basetype.Uint8Invalid)
	rec.MinHeartRate = intPtr[int16](l.MinHeartRate, basetype.Uint8Invalid)
	rec.AvgCadence = intPtr[int16](l.AvgCadence, basetype.Uint8Invalid)
	rec.MaxCadence = intPtr[int16](l.MaxCadence, basetype.Uint8Invalid)
	rec.AvgFractionalCadence = scaledPtr(l.AvgFractionalCadenceScaled())
	rec.MaxFractionalCadence = scaledPtr(l.MaxFractionalCadenceScaled())
	rec.TotalFractionalCycles = scaledPtr(l.TotalFractionalCyclesScaled())
	rec.AvgPowerW = detailInt[int16](l.AvgPower, basetype.Uint16Invalid)
	rec.MaxPowerW = detailInt[int16](l.MaxPower, basetype.Uint16Invalid)
	rec.NormalizedPowerW = detailInt[int16](l.NormalizedPower, basetype.Uint16Invalid)
	rec.AvgTemperatureC = intPtr[int16](l.AvgTemperature, basetype.Sint8Invalid)
	rec.MaxTemperatureC = intPtr[int16](l.MaxTemperature, basetype.Sint8Invalid)
}

// applySegmentLapClimbing sets grade and vertical speed of a segment lap.
func applySegmentLapClimbing(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.AvgGradePct = scaledPtr(l.AvgGradeScaled())
	rec.AvgPosGradePct = scaledPtr(l.AvgPosGradeScaled())
	rec.AvgNegGradePct = scaledPtr(l.AvgNegGradeScaled())
	rec.MaxPosGradePct = scaledPtr(l.MaxPosGradeScaled())
	rec.MaxNegGradePct = scaledPtr(l.MaxNegGradeScaled())
	rec.AvgPosVerticalSpeedMs = scaledPtr(l.AvgPosVerticalSpeedScaled())
	rec.AvgNegVerticalSpeedMs = scaledPtr(l.AvgNegVerticalSpeedScaled())
	rec.MaxPosVerticalSpeedMs = scaledPtr(l.MaxPosVerticalSpeedScaled())
	rec.MaxNegVerticalSpeedMs = scaledPtr(l.MaxNegVerticalSpeedScaled())
}

// applySegmentLapPedalAnalytics sets balance, torque effectiveness, pedal
// smoothness, platform center offset and power phases of a segment lap.
func applySegmentLapPedalAnalytics(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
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

// applySegmentLapRidingPosition sets power and cadence by position and the
// standing share of a segment lap. Empty arrays count as missing.
func applySegmentLapRidingPosition(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	if len(l.AvgPowerPosition) > 0 {
		rec.AvgPowerPositionW = widenInts[int32](l.AvgPowerPosition)
	}
	if len(l.MaxPowerPosition) > 0 {
		rec.MaxPowerPositionW = widenInts[int32](l.MaxPowerPosition)
	}
	if len(l.AvgCadencePosition) > 0 {
		rec.AvgCadencePosition = widenInts[int16](l.AvgCadencePosition)
	}
	if len(l.MaxCadencePosition) > 0 {
		rec.MaxCadencePosition = widenInts[int16](l.MaxCadencePosition)
	}
	rec.TimeStandingS = scaledPtr(l.TimeStandingScaled())
	rec.StandCount = intPtr[int32](l.StandCount, basetype.Uint16Invalid)
}

// applySegmentLapBike sets gear shifts, grit and flow of a segment lap.
func applySegmentLapBike(rec *model.SegmentLapRecord, l *mesgdef.SegmentLap) {
	rec.FrontGearShiftCount = intPtr[int32](l.FrontGearShiftCount, basetype.Uint16Invalid)
	rec.RearGearShiftCount = intPtr[int32](l.RearGearShiftCount, basetype.Uint16Invalid)
	rec.TotalGrit = float32Ptr(l.TotalGrit)
	rec.TotalFlow = float32Ptr(l.TotalFlow)
	rec.AvgGrit = float32Ptr(l.AvgGrit)
	rec.AvgFlow = float32Ptr(l.AvgFlow)
}
