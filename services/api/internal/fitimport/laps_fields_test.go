package fitimport

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// recordFields returns the names of the fields of a record for which match
// holds.
func recordFields(record any, match func(v reflect.Value) bool) []string {
	v := reflect.ValueOf(record)
	var names []string
	for _, field := range reflect.VisibleFields(v.Type()) {
		if !field.Anonymous && match(v.FieldByIndex(field.Index)) {
			names = append(names, field.Name)
		}
	}
	return names
}

// checkRecord compares every field of a record. The ID is generated, so it
// only has to be set.
func checkRecord(t *testing.T, got, want any) {
	t.Helper()
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	for _, field := range reflect.VisibleFields(g.Type()) {
		if field.Anonymous {
			continue
		}
		value := g.FieldByIndex(field.Index)
		if field.Name == "ID" {
			if value.String() == "" {
				t.Error("ID is empty")
			}
			continue
		}
		expected := w.FieldByIndex(field.Index)
		if !reflect.DeepEqual(value.Interface(), expected.Interface()) {
			t.Errorf("%s = %v, want %v", field.Name, reflect.Indirect(value), reflect.Indirect(expected))
		}
	}
}

// phaseDeg converts a raw power phase angle to degrees.
func phaseDeg(raw float64) *float64 { return new(raw / 0.7111111) }

func TestExtractLaps_AllFields(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	l := mesgdef.NewLap(nil)
	l.StartTime = start
	l.Timestamp = start.Add(10 * time.Minute)
	l.LapTrigger = typedef.LapTriggerDistance
	l.Sport = typedef.SportRunning
	l.SubSport = typedef.SubSportTrail
	l.TotalElapsedTime = 600500
	l.TotalTimerTime = 590250
	l.TotalMovingTime = 580125
	l.TotalDistance = 200050
	l.TotalAscent = 51
	l.TotalDescent = 42
	l.TotalCalories = 133
	l.EnhancedAvgSpeed = 3500
	l.AvgSpeed = 1000 // loses against the enhanced field
	l.EnhancedMaxSpeed = 4500
	l.MaxSpeed = 1100 // loses against the enhanced field
	l.AvgHeartRate = 141
	l.MaxHeartRate = 162
	l.MinHeartRate = 103
	l.AvgCadence = 84
	l.MaxCadence = 95
	l.AvgPower = 206
	l.MaxPower = 40000
	l.NormalizedPower = 218
	l.AvgTemperature = -3
	l.StartPositionLat = 536870912   // 45°
	l.StartPositionLong = 1073741824 // 90°
	l.EndPositionLat = -536870912
	l.EndPositionLong = -1073741824
	l.TotalWork = 123456
	l.Intensity = typedef.IntensityWarmup
	l.SwimStroke = typedef.SwimStrokeButterfly
	l.NumLengths = 21
	l.NumActiveLengths = 19
	l.EnhancedAvgAltitude = 3000
	l.EnhancedMaxAltitude = 3500
	l.EnhancedMinAltitude = 2400
	l.TotalCycles = 1701
	l.TotalFatCalories = 34
	l.AvgStrokeDistance = 225
	l.FirstLengthIndex = 6
	l.AvgFractionalCadence = 64
	l.MaxFractionalCadence = 32
	l.TotalFractionalCycles = 96
	l.StrokeCount = []uint16{7, 0xFFFF}
	l.ZoneCount = []uint16{8, 9}
	l.AvgVerticalOscillation = 855
	l.AvgStanceTime = 2505
	l.AvgStanceTimePercent = 3425
	l.AvgStanceTimeBalance = 5025
	l.AvgStepLength = 11505
	l.AvgVerticalRatio = 775
	l.AvgGrade = 150
	l.AvgPosGrade = 425
	l.AvgNegGrade = -325
	l.MaxPosGrade = 1255
	l.MaxNegGrade = -1150
	l.AvgPosVerticalSpeed = 260
	l.AvgNegVerticalSpeed = -510
	l.MaxPosVerticalSpeed = 770
	l.MaxNegVerticalSpeed = -1260
	l.AvgVam = 375
	l.MaxTemperature = 17
	l.MinTemperature = -8
	l.AvgCoreTemperature = 3725
	l.MinCoreTemperature = 3650
	l.MaxCoreTemperature = 3850
	l.AvgLeftTorqueEffectiveness = 151
	l.AvgRightTorqueEffectiveness = 153
	l.AvgLeftPedalSmoothness = 41
	l.AvgRightPedalSmoothness = 43
	l.AvgCombinedPedalSmoothness = 45
	l.AvgLeftPco = -6
	l.AvgRightPco = 4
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
	l.LeftRightBalance = 0x8000 | 5125
	l.AvgLevMotorPower = 221
	l.MaxLevMotorPower = 445
	l.LevBatteryConsumption = 29
	l.TotalGrit = 10.5
	l.TotalFlow = 11.25
	l.AvgGrit = 1.625
	l.AvgFlow = 2.375
	l.JumpCount = 14
	l.PlayerScore = 22
	l.OpponentScore = 23
	l.AvgTotalHemoglobinConc = []uint16{1235, 0xFFFF}
	l.MinTotalHemoglobinConc = []uint16{1215}
	l.MaxTotalHemoglobinConc = []uint16{1275}
	l.AvgSaturatedHemoglobinPercent = []uint16{655, 0xFFFF}
	l.MinSaturatedHemoglobinPercent = []uint16{605}
	l.MaxSaturatedHemoglobinPercent = []uint16{705}
	l.AvgDepth = 8500
	l.MaxDepth = 12400
	l.EnhancedAvgRespirationRate = 2850
	l.AvgRespirationRate = 11 // loses against the enhanced field
	l.EnhancedMaxRespirationRate = 3975
	l.MaxRespirationRate = 12 // loses against the enhanced field
	l.TotalFractionalAscent = 35
	l.TotalFractionalDescent = 85
	l.RepetitionNum = 24
	l.WktStepIndex = 26
	l.EventGroup = 27
	l.GpsAccuracy = 28

	laps := ExtractLaps([]*mesgdef.Lap{l})
	if len(laps) != 1 {
		t.Fatalf("got %d laps, want 1", len(laps))
	}
	if unset := recordFields(laps[0], reflect.Value.IsZero); !slices.Equal(unset, []string{"MessageIndex"}) {
		t.Errorf("unset fields = %v, want only MessageIndex", unset)
	}
	checkRecord(t, laps[0], model.LapRecord{
		StartTime:                      start,
		EndTime:                        start.Add(10 * time.Minute),
		LapTrigger:                     "distance",
		Sport:                          "running",
		SubSport:                       "trail",
		TotalElapsedTimeS:              600.5,
		TotalTimerTimeS:                590.25,
		HasTimer:                       true,
		TotalMovingTimeS:               580.125,
		TotalDistanceM:                 2000.5,
		TotalAscentM:                   51,
		TotalDescentM:                  42,
		TotalCalories:                  133,
		AvgSpeedMS:                     3.5,
		MaxSpeedMS:                     4.5,
		AvgHeartRate:                   141,
		MaxHeartRate:                   162,
		MinHeartRate:                   103,
		AvgCadence:                     84,
		MaxCadence:                     95,
		AvgPowerW:                      206,
		MaxPowerW:                      40000,
		NormalizedPowerW:               218,
		AvgTemperatureC:                -3,
		StartLat:                       45,
		StartLng:                       90,
		EndLat:                         -45,
		EndLng:                         -90,
		TotalWorkJ:                     123456,
		Intensity:                      "warmup",
		SwimStroke:                     "butterfly",
		NumLengths:                     21,
		NumActiveLengths:               19,
		AvgAltitudeM:                   100,
		MaxAltitudeM:                   200,
		MinAltitudeM:                   -20,
		TotalCycles:                    new(int32(1701)),
		TotalFatCalories:               new(int32(34)),
		AvgStrokeDistanceM:             new(2.25),
		FirstLengthIndex:               new(int32(6)),
		AvgFractionalCadence:           new(0.5),
		MaxFractionalCadence:           new(0.25),
		TotalFractionalCycles:          new(0.75),
		StrokeCount:                    []int32{7, 0xFFFF},
		ZoneCount:                      []int32{8, 9},
		AvgVerticalOscillationMm:       new(85.5),
		AvgStanceTimeMs:                new(250.5),
		AvgStanceTimePct:               new(34.25),
		AvgStanceTimeBalancePct:        new(50.25),
		AvgStepLengthMm:                new(1150.5),
		AvgVerticalRatioPct:            new(7.75),
		AvgGradePct:                    new(1.5),
		AvgPosGradePct:                 new(4.25),
		AvgNegGradePct:                 new(-3.25),
		MaxPosGradePct:                 new(12.55),
		MaxNegGradePct:                 new(-11.5),
		AvgPosVerticalSpeedMs:          new(0.26),
		AvgNegVerticalSpeedMs:          new(-0.51),
		MaxPosVerticalSpeedMs:          new(0.77),
		MaxNegVerticalSpeedMs:          new(-1.26),
		AvgVamMs:                       new(0.375),
		MaxTemperatureC:                new(int16(17)),
		MinTemperatureC:                new(int16(-8)),
		AvgCoreTemperatureC:            new(37.25),
		MinCoreTemperatureC:            new(36.5),
		MaxCoreTemperatureC:            new(38.5),
		AvgLeftTorqueEffectivenessPct:  new(75.5),
		AvgRightTorqueEffectivenessPct: new(76.5),
		AvgLeftPedalSmoothnessPct:      new(20.5),
		AvgRightPedalSmoothnessPct:     new(21.5),
		AvgCombinedPedalSmoothnessPct:  new(22.5),
		AvgLeftPcoMm:                   new(int16(-6)),
		AvgRightPcoMm:                  new(int16(4)),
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
		LeftRightBalance:               new(51.25),
		AvgLevMotorPowerW:              new(int32(221)),
		MaxLevMotorPowerW:              new(int32(445)),
		LevBatteryConsumptionPct:       new(14.5),
		TotalGrit:                      new(10.5),
		TotalFlow:                      new(11.25),
		AvgGrit:                        new(1.625),
		AvgFlow:                        new(2.375),
		JumpCount:                      new(int32(14)),
		PlayerScore:                    new(int32(22)),
		OpponentScore:                  new(int32(23)),
		AvgTotalHemoglobinConc:         []float64{12.35, 655.35},
		MinTotalHemoglobinConc:         []float64{12.15},
		MaxTotalHemoglobinConc:         []float64{12.75},
		AvgSaturatedHemoglobinPct:      []float64{65.5, 6553.5},
		MinSaturatedHemoglobinPct:      []float64{60.5},
		MaxSaturatedHemoglobinPct:      []float64{70.5},
		AvgDepthM:                      new(8.5),
		MaxDepthM:                      new(12.4),
		AvgRespirationRate:             new(28.5),
		MaxRespirationRate:             new(39.75),
		TotalFractionalAscentM:         new(0.35),
		TotalFractionalDescentM:        new(0.85),
		RepetitionNum:                  new(int32(24)),
		WktStepIndex:                   new(int16(26)),
		EventGroup:                     new(int16(27)),
		GpsAccuracyM:                   new(int16(28)),
	})
}

// TestExtractLaps_FallbackZeroAndMissing pins the older fields used without
// their enhanced counterpart, recorded zeros, and a lap without values.
func TestExtractLaps_FallbackZeroAndMissing(t *testing.T) {
	fallback := mesgdef.NewLap(nil)
	fallback.AvgSpeed = 2500
	fallback.MaxSpeed = 3500
	fallback.AvgRespirationRate = 21
	fallback.MaxRespirationRate = 32
	fallback.AvgAltitude = 3000 // the altitude has no fallback
	fallback.AvgLeftPowerPhase = []uint8{1}
	fallback.AvgPowerPosition = []uint16{}
	fallback.StrokeCount = []uint16{}

	laps := ExtractLaps([]*mesgdef.Lap{{}, fallback, mesgdef.NewLap(nil)})
	if len(laps) != 3 {
		t.Fatalf("got %d laps, want 3", len(laps))
	}

	// Every optional value of a lap of zeros is a zero, not a missing value.
	missing := recordFields(laps[0], func(v reflect.Value) bool { return v.Kind() == reflect.Pointer && v.IsNil() })
	if want := []string{
		"AvgLeftPowerPhaseStartDeg", "AvgLeftPowerPhaseEndDeg", "AvgLeftPowerPhasePeakStartDeg", "AvgLeftPowerPhasePeakEndDeg",
		"AvgRightPowerPhaseStartDeg", "AvgRightPowerPhaseEndDeg", "AvgRightPowerPhasePeakStartDeg", "AvgRightPowerPhasePeakEndDeg",
	}; !slices.Equal(missing, want) {
		t.Errorf("missing values of a lap of zeros = %v, want %v", missing, want)
	}
	nonZero := recordFields(laps[0], func(v reflect.Value) bool { return !reflect.Indirect(v).IsValid() || !reflect.Indirect(v).IsZero() })
	nonZero = slices.DeleteFunc(nonZero, func(name string) bool { return slices.Contains(missing, name) })
	if want := []string{
		"ID", "LapTrigger", "Sport", "SubSport", "HasTimer", "Intensity", "SwimStroke", "AvgAltitudeM", "MaxAltitudeM", "MinAltitudeM",
	}; !slices.Equal(nonZero, want) {
		t.Errorf("fields of a lap of zeros with a value = %v, want %v", nonZero, want)
	}

	checkRecord(t, laps[1], model.LapRecord{
		MessageIndex:       1,
		AvgSpeedMS:         2.5,
		MaxSpeedMS:         3.5,
		AvgRespirationRate: new(21.0),
		MaxRespirationRate: new(32.0),
		AvgPowerPositionW:  []int32{},
		StrokeCount:        []int32{},
	})
	checkRecord(t, laps[2], model.LapRecord{MessageIndex: 2})

	// Only the invalid marker is a missing float, not every NaN.
	nan := mesgdef.NewLap(nil)
	nan.AvgGrit = float32(math.NaN())
	if got := ExtractLaps([]*mesgdef.Lap{nan})[0]; got.AvgGrit == nil || !math.IsNaN(*got.AvgGrit) || got.AvgFlow != nil {
		t.Errorf("grit = %v, flow = %v, want NaN and nil", got.AvgGrit, got.AvgFlow)
	}
}
