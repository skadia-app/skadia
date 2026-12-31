package model

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var testTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Every value over the whole recording has to be left out. A new field of
// ActivityData fails here until it is listed or copied.
func TestPartOfRecordingLeavesOutWholeValues(t *testing.T) {
	left := strings.Fields(`TimerTimeS MovingTimeS DeviceMovingTimeS ExportedMovingTimeS TotalsOrigins
		DistanceM ElevationGainM ElevationLossM MaxElevationM MinElevationM AvgSpeedMS MaxSpeedMS
		AvgHeartRate MaxHeartRate MinHeartRate MinHeartRateValid AvgPowerW AvgPowerValid MaxPowerW MaxPowerValid NormalizedPowerW
		AvgCadence MaxCadence AvgTemperatureC MinTemperatureC MaxTemperatureC
		TotalCalories TotalCaloriesValid AerobicTrainingEffect AerobicTrainingEffectValid AnaerobicTrainingEffect AnaerobicTrainingEffectValid
		TrainingLoadPeak TrainingLoadPeakValid AvgSpo2Pct AvgSpo2PctValid AvgRespirationRate AvgRespirationRateValid AvgStressLevel AvgStressLevelValid
		WorkoutRpe WorkoutFeel WorkoutFeelValid SessionRmssdMs SessionRmssdMsValid AvgCoreTemperatureC AvgCoreTemperatureCValid ThresholdPowerW ThresholdPowerWValid
		TimeInZoneData TSS TRIMP StartLat StartLng EndLat EndLng
		TotalCycles TotalWorkJ TotalFatCalories MetabolicCalories TotalMovingTimeS
		NumLengths NumActiveLengths AvgStrokeCount AvgStrokeDistanceM StrokeCount ZoneCount
		AvgFractionalCadence MaxFractionalCadence TotalFractionalCycles
		AvgVerticalOscillationMm AvgStanceTimeMs AvgStanceTimePct AvgStanceTimeBalancePct AvgStepLengthMm AvgVerticalRatioPct
		AvgGradePct AvgPosGradePct AvgNegGradePct MaxPosGradePct MaxNegGradePct
		AvgPosVerticalSpeedMs AvgNegVerticalSpeedMs MaxPosVerticalSpeedMs MaxNegVerticalSpeedMs AvgVamMs
		AvgAltitudeM TotalFractionalAscentM TotalFractionalDescentM
		AvgLeftTorqueEffectivenessPct AvgRightTorqueEffectivenessPct AvgLeftPedalSmoothnessPct AvgRightPedalSmoothnessPct AvgCombinedPedalSmoothnessPct
		AvgLeftPcoMm AvgRightPcoMm AvgLeftPowerPhaseStartDeg AvgLeftPowerPhaseEndDeg AvgLeftPowerPhasePeakStartDeg AvgLeftPowerPhasePeakEndDeg
		AvgRightPowerPhaseStartDeg AvgRightPowerPhaseEndDeg AvgRightPowerPhasePeakStartDeg AvgRightPowerPhasePeakEndDeg
		AvgPowerPositionW MaxPowerPositionW AvgCadencePosition MaxCadencePosition TimeStandingS StandCount
		AvgLevMotorPowerW MaxLevMotorPowerW LevBatteryConsumptionPct TotalGrit TotalFlow AvgGrit AvgFlow JumpCount
		MaxBallSpeedMs AvgBallSpeedMs PlayerScore OpponentScore OpponentName
		AvgTotalHemoglobinConc MinTotalHemoglobinConc MaxTotalHemoglobinConc AvgSaturatedHemoglobinPct MinSaturatedHemoglobinPct MaxSaturatedHemoglobinPct
		AvgDepthM MaxDepthM SurfaceIntervalS DiveNumber StartCnsPct EndCnsPct StartN2Pct EndN2Pct O2ToxicityOtu
		MaxRespirationRate MinRespirationRate SdrrHrvMs MinCoreTemperatureC MaxCoreTemperatureC
		AvgLapTimeS BestLapIndex NumLaps FirstLapIndex IntensityFactor LeftRightBalance NecLat NecLng SwcLat SwcLng
		Vo2MaxMlKgMin Vo2MaxCalibrated Vo2MaxHrSource Vo2MaxSpeedSource SuuntoVO2max SuuntoPeakEPOC SuuntoRecoveryTimeH GpsAccuracyM`)

	var full ActivityData
	v := reflect.ValueOf(&full).Elem()
	for _, field := range v.Fields() {
		fill(field)
	}
	full.Partial = false
	part := reflect.ValueOf(full.PartOfRecording()).Elem()
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		if absent := part.Field(i).IsZero(); absent != slices.Contains(left, name) {
			t.Errorf("%s: left out %v, want %v", name, absent, !absent)
		}
	}
	for _, name := range left {
		if !v.FieldByName(name).IsValid() {
			t.Errorf("%s is no field of ActivityData", name)
		}
	}
}

// fill gives v a value other than zero.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	case reflect.Struct:
		if v.Type().PkgPath() == "time" {
			v.Set(reflect.ValueOf(testTime))
			return
		}
		for _, field := range v.Fields() {
			fill(field)
		}
	}
}
