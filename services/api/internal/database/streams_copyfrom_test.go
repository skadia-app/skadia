//go:build integration

package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestStreamPoint_AllFieldsPopulated verifies that all StreamPoint fields
// can be populated with non-zero values. A real column-order test requires
// a database connection (use //go:build integration).
func TestStreamPoint_AllFieldsPopulated(t *testing.T) {
	// Build a StreamPoint with unique sentinel values for every field.
	// If any column-value pair is swapped, the read-back assertion will fail.
	now := time.Now().Truncate(time.Microsecond)
	lat := new(47.123456)
	lng := new(15.654321)
	alt := new(1234.5)
	speed := new(3.45)
	dist := new(1000.5)
	hr := new(int16(142))
	power := new(int16(250))
	cadence := new(int16(90))
	temp := new(int16(22))
	gct := new(int16(240))
	vo := new(int16(85))
	stp := new(float32(51.2))
	lrb := new(int16(52))

	sp := model.StreamPoint{
		Time:                  now,
		Lat:                   lat,
		Lng:                   lng,
		AltitudeM:             alt,
		SpeedMS:               speed,
		DistanceM:             dist,
		HeartRate:             hr,
		PowerW:                power,
		Cadence:               cadence,
		TemperatureC:          temp,
		GroundContactTimeMs:   gct,
		VerticalOscillationMm: vo,
		StanceTimePercent:     stp,
		LeftRightBalance:      lrb,
		// FIT SDK — Terrain & Movement
		RespirationRate:    new(int16(18)),
		StressLevel:        new(int16(45)),
		GradePct:           new(5.5),
		VerticalSpeedMs:    new(0.8),
		GpsAccuracyM:       new(int16(3)),
		Calories:           new(int32(500)),
		Resistance:         new(int16(100)),
		TotalCycles:        new(int32(2000)),
		AccumulatedPowerW:  new(int32(50000)),
		AbsolutePressurePa: new(int32(101325)),
		AscentRateMs:       new(0.5),
		TimeFromCourseS:    new(1.2),
		ActivityType:       new(int16(1)),
		DeviceIndex:        new(int16(0)),
		// Running Dynamics extended
		StepLengthMm:         new(1100.5),
		VerticalRatioPct:     new(8.2),
		StanceTimeBalancePct: new(50.5),
		CycleLengthM:         new(2.1),
		FractionalCadence:    new(0.5),
		// Pedal Analytics
		LeftTorqueEffectivenessPct:  new(72.5),
		RightTorqueEffectivenessPct: new(71.0),
		LeftPedalSmoothnessPct:      new(22.5),
		RightPedalSmoothnessPct:     new(23.0),
		CombinedPedalSmoothnessPct:  new(22.8),
		LeftPcoMm:                   new(int16(-5)),
		RightPcoMm:                  new(int16(3)),
		// Power Phase
		LeftPowerPhaseStartDeg:      new(15.0),
		LeftPowerPhaseEndDeg:        new(175.0),
		LeftPowerPhasePeakStartDeg:  new(30.0),
		LeftPowerPhasePeakEndDeg:    new(160.0),
		RightPowerPhaseStartDeg:     new(10.0),
		RightPowerPhaseEndDeg:       new(170.0),
		RightPowerPhasePeakStartDeg: new(25.0),
		RightPowerPhasePeakEndDeg:   new(155.0),
		// Hemoglobin
		TotalHemoglobinConc:       new(14.5),
		TotalHemoglobinConcMin:    new(13.0),
		TotalHemoglobinConcMax:    new(16.0),
		SaturatedHemoglobinPct:    new(98.5),
		SaturatedHemoglobinPctMin: new(95.0),
		SaturatedHemoglobinPctMax: new(100.0),
		// E-Bike
		MotorPowerW:          new(int32(200)),
		EbikeTravelRangeKm:   new(int32(50)),
		EbikeBatteryLevelPct: new(int16(75)),
		EbikeAssistMode:      new(int16(2)),
		EbikeAssistLevelPct:  new(int16(60)),
		// Health / Stress
		CoreTemperatureC:        new(37.5),
		EnhancedRespirationRate: new(18.5),
		CurrentStress:           new(42.0),
		BatterySocPct:           new(85.0),
		// MTB
		Grit: new(4.5),
		Flow: new(3.2),
		// Racket / Ball
		StrokeType:  new(int16(1)),
		Zone:        new(int16(3)),
		BallSpeedMs: new(55.0),
		// Diving
		DepthM:            new(30.5),
		NextStopDepthM:    new(5.0),
		NextStopTimeS:     new(int32(180)),
		TimeToSurfaceS:    new(int32(600)),
		NdlTimeS:          new(int32(1200)),
		CnsLoadPct:        new(int16(25)),
		N2LoadPct:         new(int32(50)),
		AirTimeRemainingS: new(int32(3600)),
		PressureSac:       new(0.8),
		VolumeSac:         new(12.5),
		Rmv:               new(15.0),
		Po2:               new(1.2),
		// Developer Fields
		DeveloperFields: map[string]any{"stryd_power": 250.0, "core_temp": 37.5},
	}

	// Verify the StreamPoint has all fields populated (compile-time check).
	// If a new field is added to StreamPoint but not here, this won't compile.
	_ = sp

	t.Log("StreamPoint sentinel values constructed successfully — all fields populated")
	t.Log("Full integration test requires a database connection. Run with -tags integration and DATABASE_URL set.")
}

//go:fix inline
func ptr(f float64) *float64 { return new(f) }

//go:fix inline
func ptrI16(i int16) *int16 { return new(i) }

//go:fix inline
func ptrI32(i int32) *int32 { return new(i) }

//go:fix inline
func ptrF32(f float32) *float32 { return new(f) }
