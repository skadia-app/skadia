package fitimport

import (
	"math"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func applySessionTotals(data *model.ActivityData, session *mesgdef.Session) {
	// Time (uint32, Scale: 1000 → seconds)
	if session.TotalElapsedTime != 0xFFFFFFFF {
		data.ElapsedTimeS = int(session.TotalElapsedTime / 1000)
	}
	if session.TotalTimerTime != 0xFFFFFFFF {
		data.DeviceMovingTimeS = int(math.Round(float64(session.TotalTimerTime) / 1000))
		data.TimerTimeS = new(data.DeviceMovingTimeS)
	}

	// Distance (uint32, Scale: 100 → meters)
	if session.TotalDistance != 0xFFFFFFFF {
		data.DistanceM = float64(session.TotalDistance) / 100.0
		data.TotalsOrigins.Distance = model.OriginDeviceSession
	} else {
		data.TotalsOrigins.Distance = model.OriginParserDerived
	}

	// Elevation
	data.TotalsOrigins.Elevation = model.OriginParserDerived
	if session.TotalAscent != 0xFFFF {
		data.ElevationGainM = float64(session.TotalAscent)
		data.TotalsOrigins.Elevation = model.OriginDeviceSession
	}
	if session.TotalDescent != 0xFFFF {
		data.ElevationLossM = float64(session.TotalDescent)
		data.TotalsOrigins.Elevation = model.OriginDeviceSession
	}
	// Enhanced altitude: uint32, Scale: 5, Offset: 500
	if session.EnhancedMaxAltitude != 0xFFFFFFFF {
		data.MaxElevationM = float64(session.EnhancedMaxAltitude)/5.0 - 500.0
	}
	if session.EnhancedMinAltitude != 0xFFFFFFFF {
		data.MinElevationM = float64(session.EnhancedMinAltitude)/5.0 - 500.0
	}

	// Speed (uint32, Scale: 1000 → m/s)
	if session.EnhancedAvgSpeed != 0xFFFFFFFF && session.EnhancedAvgSpeed != 0 {
		data.AvgSpeedMS = float64(session.EnhancedAvgSpeed) / 1000.0
	} else if session.AvgSpeed != 0xFFFF {
		data.AvgSpeedMS = float64(session.AvgSpeed) / 1000.0
	}
	if session.EnhancedMaxSpeed != 0xFFFFFFFF && session.EnhancedMaxSpeed != 0 {
		data.MaxSpeedMS = float64(session.EnhancedMaxSpeed) / 1000.0
	} else if session.MaxSpeed != 0xFFFF {
		data.MaxSpeedMS = float64(session.MaxSpeed) / 1000.0
	}
}

func applySessionSummary(data *model.ActivityData, session *mesgdef.Session) {
	// Heart rate
	if session.AvgHeartRate != 0xFF && session.AvgHeartRate != 0 {
		data.AvgHeartRate = float64(session.AvgHeartRate)
	}
	if session.MaxHeartRate != 0xFF && session.MaxHeartRate != 0 {
		data.MaxHeartRate = int(session.MaxHeartRate)
	}

	// Power
	if session.AvgPower != 0xFFFF && session.AvgPower != 0 {
		data.AvgPowerW = float64(session.AvgPower)
	}
	if session.MaxPower != 0xFFFF && session.MaxPower != 0 {
		data.MaxPowerW = int(session.MaxPower)
	}
	if session.NormalizedPower != 0xFFFF && session.NormalizedPower != 0 {
		data.NormalizedPowerW = float64(session.NormalizedPower)
	}

	// Cadence
	if session.AvgCadence != 0xFF && session.AvgCadence != 0 {
		data.AvgCadence = float64(session.AvgCadence)
	}
	if session.MaxCadence != basetype.Uint8Invalid && session.MaxCadence != 0 {
		data.MaxCadence = int(session.MaxCadence)
	}

	// Temperature
	if session.AvgTemperature != 0x7F {
		data.AvgTemperatureC = float64(session.AvgTemperature)
	}
	if session.MinTemperature != basetype.Sint8Invalid {
		v := float64(session.MinTemperature)
		data.MinTemperatureC = &v
	}
	if session.MaxTemperature != basetype.Sint8Invalid {
		v := float64(session.MaxTemperature)
		data.MaxTemperatureC = &v
	}

	// TSS (uint16, Scale: 10)
	if session.TrainingStressScore != 0xFFFF {
		data.TSS = float64(session.TrainingStressScore) / 10.0
	}

	// Min heart rate
	if session.MinHeartRate != basetype.Uint8Invalid {
		data.MinHeartRate = int(session.MinHeartRate)
		data.MinHeartRateValid = true
	}
	// Total calories
	if session.TotalCalories != basetype.Uint16Invalid {
		data.TotalCalories = int(session.TotalCalories)
		data.TotalCaloriesValid = true
	}
	// Training effects (uint8, scale: 10)
	if session.TotalTrainingEffect != basetype.Uint8Invalid {
		data.AerobicTrainingEffect = float64(session.TotalTrainingEffect) / 10.0
		data.AerobicTrainingEffectValid = true
	}
	if session.TotalAnaerobicTrainingEffect != basetype.Uint8Invalid {
		data.AnaerobicTrainingEffect = float64(session.TotalAnaerobicTrainingEffect) / 10.0
		data.AnaerobicTrainingEffectValid = true
	}
	// Training load peak (int32, Scale: 65536)
	if session.TrainingLoadPeak != basetype.Sint32Invalid {
		data.TrainingLoadPeak = float64(session.TrainingLoadPeak) / 65536.0
		data.TrainingLoadPeakValid = true
	}
	// SpO2, stress
	if session.AvgSpo2 != basetype.Uint8Invalid {
		data.AvgSpo2Pct = int(session.AvgSpo2)
		data.AvgSpo2PctValid = true
	}
	if session.AvgStress != basetype.Uint8Invalid {
		data.AvgStressLevel = int(session.AvgStress)
		data.AvgStressLevelValid = true
	}
	// Respiration (uint16, Scale: 100)
	if session.EnhancedAvgRespirationRate != basetype.Uint16Invalid {
		data.AvgRespirationRate = float64(session.EnhancedAvgRespirationRate) / 100.0
		data.AvgRespirationRateValid = true
	}
	// RPE, feel
	if session.WorkoutRpe != basetype.Uint8Invalid {
		data.WorkoutRpe = int(session.WorkoutRpe)
	}
	if session.WorkoutFeel != basetype.Uint8Invalid {
		data.WorkoutFeel = int(session.WorkoutFeel)
		data.WorkoutFeelValid = true
	}
	// HRV RMSSD
	if session.RmssdHrv != basetype.Uint8Invalid {
		data.SessionRmssdMs = int(session.RmssdHrv)
		data.SessionRmssdMsValid = true
	}
	// Threshold power
	if session.ThresholdPower != basetype.Uint16Invalid {
		data.ThresholdPowerW = int(session.ThresholdPower)
		data.ThresholdPowerWValid = true
	}
	// Core temperature (uint16, Scale: 100)
	if session.AvgCoreTemperature != basetype.Uint16Invalid {
		data.AvgCoreTemperatureC = float64(session.AvgCoreTemperature) / 100.0
		data.AvgCoreTemperatureCValid = true
	}
}

func applySessionWork(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Movement / Cycles ===
	if session.TotalCycles != basetype.Uint32Invalid {
		v := int32(session.TotalCycles)
		data.TotalCycles = &v
	}
	if session.TotalWork != basetype.Uint32Invalid {
		v := int32(session.TotalWork)
		data.TotalWorkJ = &v
	}
	if session.TotalFatCalories != basetype.Uint16Invalid {
		v := int32(session.TotalFatCalories)
		data.TotalFatCalories = &v
	}
	if session.MetabolicCalories != basetype.Uint16Invalid {
		v := int32(session.MetabolicCalories)
		data.MetabolicCalories = &v
	}
	if session.TotalMovingTime != basetype.Uint32Invalid {
		v := float64(session.TotalMovingTime) / 1000.0
		data.TotalMovingTimeS = &v
	}
}

func applySessionTerrain(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Grade ===
	if session.AvgGrade != basetype.Sint16Invalid {
		v := float64(session.AvgGrade) / 100.0
		data.AvgGradePct = &v
	}
	if session.AvgPosGrade != basetype.Sint16Invalid {
		v := float64(session.AvgPosGrade) / 100.0
		data.AvgPosGradePct = &v
	}
	if session.AvgNegGrade != basetype.Sint16Invalid {
		v := float64(session.AvgNegGrade) / 100.0
		data.AvgNegGradePct = &v
	}
	if session.MaxPosGrade != basetype.Sint16Invalid {
		v := float64(session.MaxPosGrade) / 100.0
		data.MaxPosGradePct = &v
	}
	if session.MaxNegGrade != basetype.Sint16Invalid {
		v := float64(session.MaxNegGrade) / 100.0
		data.MaxNegGradePct = &v
	}

	// === FIT SDK — Vertical Speed ===
	if session.AvgPosVerticalSpeed != basetype.Sint16Invalid {
		v := float64(session.AvgPosVerticalSpeed) / 1000.0
		data.AvgPosVerticalSpeedMs = &v
	}
	if session.AvgNegVerticalSpeed != basetype.Sint16Invalid {
		v := float64(session.AvgNegVerticalSpeed) / 1000.0
		data.AvgNegVerticalSpeedMs = &v
	}
	if session.MaxPosVerticalSpeed != basetype.Sint16Invalid {
		v := float64(session.MaxPosVerticalSpeed) / 1000.0
		data.MaxPosVerticalSpeedMs = &v
	}
	if session.MaxNegVerticalSpeed != basetype.Sint16Invalid {
		v := float64(session.MaxNegVerticalSpeed) / 1000.0
		data.MaxNegVerticalSpeedMs = &v
	}
	if session.AvgVam != basetype.Uint16Invalid {
		v := float64(session.AvgVam) / 1000.0
		data.AvgVamMs = &v
	}

	// === FIT SDK — Altitude Extended ===
	if session.EnhancedAvgAltitude != basetype.Uint32Invalid {
		v := float64(session.EnhancedAvgAltitude)/5.0 - 500.0
		data.AvgAltitudeM = &v
	}
	if session.TotalFractionalAscent != basetype.Uint8Invalid {
		v := float64(session.TotalFractionalAscent) / 100.0
		data.TotalFractionalAscentM = &v
	}
	if session.TotalFractionalDescent != basetype.Uint8Invalid {
		v := float64(session.TotalFractionalDescent) / 100.0
		data.TotalFractionalDescentM = &v
	}
}

func applySessionHemoglobin(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Hemoglobin (arrays, multi-sensor) ===
	if len(session.AvgTotalHemoglobinConc) > 0 {
		hb := make([]float64, 0, len(session.AvgTotalHemoglobinConc))
		for _, v := range session.AvgTotalHemoglobinConc {
			if v != basetype.Uint16Invalid {
				hb = append(hb, float64(v)/100.0)
			}
		}
		if len(hb) > 0 {
			data.AvgTotalHemoglobinConc = hb
		}
	}
	if len(session.MinTotalHemoglobinConc) > 0 {
		hb := make([]float64, 0, len(session.MinTotalHemoglobinConc))
		for _, v := range session.MinTotalHemoglobinConc {
			if v != basetype.Uint16Invalid {
				hb = append(hb, float64(v)/100.0)
			}
		}
		if len(hb) > 0 {
			data.MinTotalHemoglobinConc = hb
		}
	}
	if len(session.MaxTotalHemoglobinConc) > 0 {
		hb := make([]float64, 0, len(session.MaxTotalHemoglobinConc))
		for _, v := range session.MaxTotalHemoglobinConc {
			if v != basetype.Uint16Invalid {
				hb = append(hb, float64(v)/100.0)
			}
		}
		if len(hb) > 0 {
			data.MaxTotalHemoglobinConc = hb
		}
	}
	if len(session.AvgSaturatedHemoglobinPercent) > 0 {
		hb := make([]float64, 0, len(session.AvgSaturatedHemoglobinPercent))
		for _, v := range session.AvgSaturatedHemoglobinPercent {
			if v != basetype.Uint16Invalid {
				hb = append(hb, float64(v)/10.0)
			}
		}
		if len(hb) > 0 {
			data.AvgSaturatedHemoglobinPct = hb
		}
	}
	if len(session.MinSaturatedHemoglobinPercent) > 0 {
		hb := make([]float64, 0, len(session.MinSaturatedHemoglobinPercent))
		for _, v := range session.MinSaturatedHemoglobinPercent {
			if v != basetype.Uint16Invalid {
				hb = append(hb, float64(v)/10.0)
			}
		}
		if len(hb) > 0 {
			data.MinSaturatedHemoglobinPct = hb
		}
	}
	if len(session.MaxSaturatedHemoglobinPercent) > 0 {
		hb := make([]float64, 0, len(session.MaxSaturatedHemoglobinPercent))
		for _, v := range session.MaxSaturatedHemoglobinPercent {
			if v != basetype.Uint16Invalid {
				hb = append(hb, float64(v)/10.0)
			}
		}
		if len(hb) > 0 {
			data.MaxSaturatedHemoglobinPct = hb
		}
	}
}

func applySessionExtendedVitals(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Respiration / HRV Extended ===
	if session.EnhancedMaxRespirationRate != basetype.Uint16Invalid {
		v := float64(session.EnhancedMaxRespirationRate) / 100.0
		data.MaxRespirationRate = &v
	}
	if session.EnhancedMinRespirationRate != basetype.Uint16Invalid {
		v := float64(session.EnhancedMinRespirationRate) / 100.0
		data.MinRespirationRate = &v
	}
	if session.SdrrHrv != basetype.Uint8Invalid {
		v := int16(session.SdrrHrv)
		data.SdrrHrvMs = &v
	}

	// === FIT SDK — Temperature Extended ===
	if session.MinCoreTemperature != basetype.Uint16Invalid {
		v := float64(session.MinCoreTemperature) / 100.0
		data.MinCoreTemperatureC = &v
	}
	if session.MaxCoreTemperature != basetype.Uint16Invalid {
		v := float64(session.MaxCoreTemperature) / 100.0
		data.MaxCoreTemperatureC = &v
	}
}

func applySessionLapAndProfileSummary(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Misc ===
	if session.AvgLapTime != basetype.Uint32Invalid {
		v := float64(session.AvgLapTime) / 1000.0
		data.AvgLapTimeS = &v
	}
	if session.BestLapIndex != basetype.Uint16Invalid {
		v := int16(session.BestLapIndex)
		data.BestLapIndex = &v
	}
	if session.NumLaps != basetype.Uint16Invalid {
		v := int32(session.NumLaps)
		data.NumLaps = &v
	}
	if session.FirstLapIndex != basetype.Uint16Invalid {
		v := int32(session.FirstLapIndex)
		data.FirstLapIndex = &v
	}
	if session.IntensityFactor != basetype.Uint16Invalid {
		v := float64(session.IntensityFactor) / 1000.0
		data.IntensityFactor = &v
	}
	// LeftRightBalance (LeftRightBalance100: uint16, mask 0x3FFF, scale /100)
	if session.LeftRightBalance != typedef.LeftRightBalance100Invalid {
		v := float64(uint16(session.LeftRightBalance)&0x3FFF) / 100.0
		data.LeftRightBalance = &v
	}
	if session.SportProfileName != basetype.StringInvalid && session.SportProfileName != "" {
		data.SportProfileName = &session.SportProfileName
	}
	if session.SportIndex != basetype.Uint8Invalid {
		v := int16(session.SportIndex)
		data.SportIndex = &v
	}
}
