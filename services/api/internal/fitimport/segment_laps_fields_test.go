package fitimport

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestExtractSegmentLaps_AllFields(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	l := mesgdef.NewSegmentLap(nil)
	l.MessageIndex = 33
	l.StartTime = start
	l.Timestamp = start.Add(5 * time.Minute)
	l.Name = "Example climb"
	l.Uuid = "example-segment"
	l.Status = typedef.SegmentLapStatusFail
	l.Manufacturer = 40000 // wraps around in the signed column type
	l.Sport = typedef.SportCycling
	l.SubSport = typedef.SubSportMountain
	l.Event = typedef.EventLap
	l.EventType = typedef.EventTypeStopAll
	l.EventGroup = 11
	l.SportEvent = typedef.SportEventTraining
	l.StartPositionLat = 536870912   // 45°
	l.StartPositionLong = 1073741824 // 90°
	l.EndPositionLat = -536870912
	l.EndPositionLong = -1073741824
	l.NecLat = 268435456 // 22.5°
	l.NecLong = 134217728
	l.SwcLat = -268435456
	l.SwcLong = -134217728
	l.TotalElapsedTime = 300500
	l.TotalTimerTime = 290250
	l.TotalMovingTime = 280125
	l.ActiveTime = 270750
	l.TotalDistance = 150050
	l.TotalAscent = 51
	l.TotalDescent = 42
	l.TotalCycles = 1701
	l.TotalWork = 123456
	l.EnhancedAvgAltitude = 3000
	l.EnhancedMaxAltitude = 3500
	l.EnhancedMinAltitude = 2400
	l.AvgAltitude = 1 // not used
	l.TotalFractionalAscent = 35
	l.TotalFractionalDescent = 85
	l.AvgSpeed = 3500
	l.MaxSpeed = 4500
	l.AvgHeartRate = 141
	l.MaxHeartRate = 162
	l.MinHeartRate = 103
	l.AvgCadence = 84
	l.MaxCadence = 95
	l.AvgFractionalCadence = 64
	l.MaxFractionalCadence = 32
	l.TotalFractionalCycles = 96
	l.AvgPower = 206
	l.MaxPower = 407
	l.NormalizedPower = 218
	l.LeftRightBalance = 0x8000 | 5125
	l.AvgGrade = 150
	l.AvgPosGrade = 425
	l.AvgNegGrade = -325
	l.MaxPosGrade = 1250
	l.MaxNegGrade = -1150
	l.AvgPosVerticalSpeed = 260
	l.AvgNegVerticalSpeed = -510
	l.MaxPosVerticalSpeed = 770
	l.MaxNegVerticalSpeed = -1260
	l.AvgTemperature = -3
	l.MaxTemperature = 17
	l.GpsAccuracy = 28
	l.TotalCalories = 133
	l.TotalFatCalories = 34
	l.AvgLeftTorqueEffectiveness = 151
	l.AvgRightTorqueEffectiveness = 153
	l.AvgLeftPedalSmoothness = 41
	l.AvgRightPedalSmoothness = 43
	l.AvgCombinedPedalSmoothness = 47
	l.AvgLeftPco = -6
	l.AvgRightPco = 5
	l.AvgLeftPowerPhase = []uint8{1, 2}
	l.AvgLeftPowerPhasePeak = []uint8{3, 4}
	l.AvgRightPowerPhase = []uint8{5, 6}
	l.AvgRightPowerPhasePeak = []uint8{7, 0xFF} // the invalid marker is converted too
	l.AvgPowerPosition = []uint16{201, 40001}
	l.MaxPowerPosition = []uint16{403}
	l.AvgCadencePosition = []uint8{81, 0xFF}
	l.MaxCadencePosition = []uint8{98}
	l.TimeStanding = 13500
	l.StandCount = 13
	l.FrontGearShiftCount = 15
	l.RearGearShiftCount = 16
	l.TotalGrit = 10.5
	l.TotalFlow = 11.75
	l.AvgGrit = 1.625
	l.AvgFlow = 2.375
	l.RepetitionNum = 24
	l.WktStepIndex = 26

	laps := ExtractSegmentLaps([]*mesgdef.SegmentLap{l})
	if len(laps) != 1 {
		t.Fatalf("got %d segment laps, want 1", len(laps))
	}
	if unset := recordFields(laps[0], reflect.Value.IsZero); len(unset) != 0 {
		t.Errorf("unset fields = %v, want none", unset)
	}
	checkRecord(t, laps[0], model.SegmentLapRecord{
		MessageIndex:                   33,
		Timestamp:                      new(start.Add(5 * time.Minute)),
		StartTime:                      &start,
		Name:                           new("Example climb"),
		UUID:                           new("example-segment"),
		Status:                         new(int16(1)),
		Manufacturer:                   new(int16(40000 - 65536)),
		Sport:                          new(int16(2)),
		SubSport:                       new(int16(8)),
		Event:                          new(int16(9)),
		EventType:                      new(int16(4)),
		EventGroup:                     new(int16(11)),
		SportEvent:                     new(int16(6)),
		StartLat:                       new(45.0),
		StartLng:                       new(90.0),
		EndLat:                         new(-45.0),
		EndLng:                         new(-90.0),
		NecLat:                         new(22.5),
		NecLng:                         new(11.25),
		SwcLat:                         new(-22.5),
		SwcLng:                         new(-11.25),
		TotalElapsedTimeS:              new(300.5),
		TotalTimerTimeS:                new(290.25),
		TotalMovingTimeS:               new(280.125),
		ActiveTimeS:                    new(270.75),
		TotalDistanceM:                 new(1500.5),
		TotalAscentM:                   new(int32(51)),
		TotalDescentM:                  new(int32(42)),
		TotalCycles:                    new(int32(1701)),
		TotalWorkJ:                     new(int32(123456)),
		AvgAltitudeM:                   new(100.0),
		MaxAltitudeM:                   new(200.0),
		MinAltitudeM:                   new(-20.0),
		TotalFractionalAscentM:         new(0.35),
		TotalFractionalDescentM:        new(0.85),
		AvgSpeedMs:                     new(3.5),
		MaxSpeedMs:                     new(4.5),
		AvgHeartRate:                   new(int16(141)),
		MaxHeartRate:                   new(int16(162)),
		MinHeartRate:                   new(int16(103)),
		AvgCadence:                     new(int16(84)),
		MaxCadence:                     new(int16(95)),
		AvgFractionalCadence:           new(0.5),
		MaxFractionalCadence:           new(0.25),
		TotalFractionalCycles:          new(0.75),
		AvgPowerW:                      new(int16(206)),
		MaxPowerW:                      new(int16(407)),
		NormalizedPowerW:               new(int16(218)),
		LeftRightBalance:               new(51.25),
		AvgGradePct:                    new(1.5),
		AvgPosGradePct:                 new(4.25),
		AvgNegGradePct:                 new(-3.25),
		MaxPosGradePct:                 new(12.5),
		MaxNegGradePct:                 new(-11.5),
		AvgPosVerticalSpeedMs:          new(0.26),
		AvgNegVerticalSpeedMs:          new(-0.51),
		MaxPosVerticalSpeedMs:          new(0.77),
		MaxNegVerticalSpeedMs:          new(-1.26),
		AvgTemperatureC:                new(int16(-3)),
		MaxTemperatureC:                new(int16(17)),
		GpsAccuracyM:                   new(int16(28)),
		TotalCalories:                  new(int32(133)),
		TotalFatCalories:               new(int32(34)),
		AvgLeftTorqueEffectivenessPct:  new(75.5),
		AvgRightTorqueEffectivenessPct: new(76.5),
		AvgLeftPedalSmoothnessPct:      new(20.5),
		AvgRightPedalSmoothnessPct:     new(21.5),
		AvgCombinedPedalSmoothnessPct:  new(23.5),
		AvgLeftPcoMm:                   new(int16(-6)),
		AvgRightPcoMm:                  new(int16(5)),
		AvgLeftPowerPhaseStartDeg:      phaseDeg(1),
		AvgLeftPowerPhaseEndDeg:        phaseDeg(2),
		AvgLeftPowerPhasePeakStartDeg:  phaseDeg(3),
		AvgLeftPowerPhasePeakEndDeg:    phaseDeg(4),
		AvgRightPowerPhaseStartDeg:     phaseDeg(5),
		AvgRightPowerPhaseEndDeg:       phaseDeg(6),
		AvgRightPowerPhasePeakStartDeg: phaseDeg(7),
		AvgRightPowerPhasePeakEndDeg:   phaseDeg(255),
		AvgPowerPositionW:              []int32{201, 40001},
		MaxPowerPositionW:              []int32{403},
		AvgCadencePosition:             []int16{81, 255},
		MaxCadencePosition:             []int16{98},
		TimeStandingS:                  new(13.5),
		StandCount:                     new(int32(13)),
		FrontGearShiftCount:            new(int32(15)),
		RearGearShiftCount:             new(int32(16)),
		TotalGrit:                      new(10.5),
		TotalFlow:                      new(11.75),
		AvgGrit:                        new(1.625),
		AvgFlow:                        new(2.375),
		RepetitionNum:                  new(int32(24)),
		WktStepIndex:                   new(int16(26)),
	})
}

// TestExtractSegmentLaps_ZeroAndMissing pins recorded zeros and a segment lap
// without values. Unlike laps, empty position arrays count as missing.
func TestExtractSegmentLaps_ZeroAndMissing(t *testing.T) {
	short := mesgdef.NewSegmentLap(nil)
	short.MessageIndex = 1
	short.AvgLeftPowerPhase = []uint8{1}
	short.AvgPowerPosition = []uint16{}
	short.MaxPowerPosition = []uint16{}
	short.AvgCadencePosition = []uint8{}
	short.MaxCadencePosition = []uint8{}

	laps := ExtractSegmentLaps([]*mesgdef.SegmentLap{{}, short, mesgdef.NewSegmentLap(nil)})
	if len(laps) != 3 {
		t.Fatalf("got %d segment laps, want 3", len(laps))
	}

	missing := recordFields(laps[0], func(v reflect.Value) bool { return v.Kind() == reflect.Pointer && v.IsNil() })
	if want := []string{
		"Timestamp", "StartTime", "Name", "UUID",
		"AvgLeftPowerPhaseStartDeg", "AvgLeftPowerPhaseEndDeg", "AvgLeftPowerPhasePeakStartDeg", "AvgLeftPowerPhasePeakEndDeg",
		"AvgRightPowerPhaseStartDeg", "AvgRightPowerPhaseEndDeg", "AvgRightPowerPhasePeakStartDeg", "AvgRightPowerPhasePeakEndDeg",
	}; !slices.Equal(missing, want) {
		t.Errorf("missing values of a segment lap of zeros = %v, want %v", missing, want)
	}
	nonZero := recordFields(laps[0], func(v reflect.Value) bool { return !reflect.Indirect(v).IsValid() || !reflect.Indirect(v).IsZero() })
	nonZero = slices.DeleteFunc(nonZero, func(name string) bool { return slices.Contains(missing, name) })
	if want := []string{"ID", "AvgAltitudeM", "MaxAltitudeM", "MinAltitudeM"}; !slices.Equal(nonZero, want) {
		t.Errorf("fields of a segment lap of zeros with a value = %v, want %v", nonZero, want)
	}

	checkRecord(t, laps[1], model.SegmentLapRecord{MessageIndex: 1})
	checkRecord(t, laps[2], model.SegmentLapRecord{MessageIndex: -1})
}
