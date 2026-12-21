package fitimport

import (
	"math"
	"strings"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func applySessionSwimming(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Swimming ===
	if session.SwimStroke != typedef.SwimStrokeInvalid {
		v := strings.ToLower(session.SwimStroke.String())
		data.SwimStroke = &v
	}
	if session.PoolLength != basetype.Uint16Invalid {
		v := float64(session.PoolLength) / 100.0
		data.PoolLengthM = &v
	}
	if session.PoolLengthUnit != typedef.DisplayMeasureInvalid {
		v := strings.ToLower(session.PoolLengthUnit.String())
		data.PoolLengthUnit = &v
	}
	if session.NumLengths != basetype.Uint16Invalid {
		v := int32(session.NumLengths)
		data.NumLengths = &v
	}
	if session.NumActiveLengths != basetype.Uint16Invalid {
		v := int32(session.NumActiveLengths)
		data.NumActiveLengths = &v
	}
	if session.AvgStrokeCount != basetype.Uint32Invalid {
		v := float64(session.AvgStrokeCount) / 10.0
		data.AvgStrokeCount = &v
	}
	if session.AvgStrokeDistance != basetype.Uint16Invalid {
		v := float64(session.AvgStrokeDistance) / 100.0
		data.AvgStrokeDistanceM = &v
	}
	// StrokeCount []uint16 → []int32
	if len(session.StrokeCount) > 0 {
		sc := make([]int32, 0, len(session.StrokeCount))
		for _, v := range session.StrokeCount {
			if v != basetype.Uint16Invalid {
				sc = append(sc, int32(v))
			}
		}
		if len(sc) > 0 {
			data.StrokeCount = sc
		}
	}
	// ZoneCount []uint16 → []int32
	if len(session.ZoneCount) > 0 {
		zc := make([]int32, 0, len(session.ZoneCount))
		for _, v := range session.ZoneCount {
			if v != basetype.Uint16Invalid {
				zc = append(zc, int32(v))
			}
		}
		if len(zc) > 0 {
			data.ZoneCount = zc
		}
	}
}

func applySessionGait(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Cadence Extended ===
	if session.AvgFractionalCadence != basetype.Uint8Invalid {
		v := float64(session.AvgFractionalCadence) / 128.0
		data.AvgFractionalCadence = &v
	}
	if session.MaxFractionalCadence != basetype.Uint8Invalid {
		v := float64(session.MaxFractionalCadence) / 128.0
		data.MaxFractionalCadence = &v
	}
	if session.TotalFractionalCycles != basetype.Uint8Invalid {
		v := float64(session.TotalFractionalCycles) / 128.0
		data.TotalFractionalCycles = &v
	}

	// === FIT SDK — Running Dynamics ===
	if session.AvgVerticalOscillation != basetype.Uint16Invalid {
		v := float64(session.AvgVerticalOscillation) / 10.0
		data.AvgVerticalOscillationMm = &v
	}
	if session.AvgStanceTime != basetype.Uint16Invalid {
		v := float64(session.AvgStanceTime) / 10.0
		data.AvgStanceTimeMs = &v
	}
	if session.AvgStanceTimePercent != basetype.Uint16Invalid {
		v := float64(session.AvgStanceTimePercent) / 100.0
		data.AvgStanceTimePct = &v
	}
	if session.AvgStanceTimeBalance != basetype.Uint16Invalid {
		v := float64(session.AvgStanceTimeBalance) / 100.0
		data.AvgStanceTimeBalancePct = &v
	}
	if session.AvgStepLength != basetype.Uint16Invalid {
		v := float64(session.AvgStepLength) / 10.0
		data.AvgStepLengthMm = &v
	}
	if session.AvgVerticalRatio != basetype.Uint16Invalid {
		v := float64(session.AvgVerticalRatio) / 100.0
		data.AvgVerticalRatioPct = &v
	}
}

func applySessionPedalAnalytics(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Pedal Analytics ===
	if session.AvgLeftTorqueEffectiveness != basetype.Uint8Invalid {
		v := float64(session.AvgLeftTorqueEffectiveness) / 2.0
		data.AvgLeftTorqueEffectivenessPct = &v
	}
	if session.AvgRightTorqueEffectiveness != basetype.Uint8Invalid {
		v := float64(session.AvgRightTorqueEffectiveness) / 2.0
		data.AvgRightTorqueEffectivenessPct = &v
	}
	if session.AvgLeftPedalSmoothness != basetype.Uint8Invalid {
		v := float64(session.AvgLeftPedalSmoothness) / 2.0
		data.AvgLeftPedalSmoothnessPct = &v
	}
	if session.AvgRightPedalSmoothness != basetype.Uint8Invalid {
		v := float64(session.AvgRightPedalSmoothness) / 2.0
		data.AvgRightPedalSmoothnessPct = &v
	}
	if session.AvgCombinedPedalSmoothness != basetype.Uint8Invalid {
		v := float64(session.AvgCombinedPedalSmoothness) / 2.0
		data.AvgCombinedPedalSmoothnessPct = &v
	}
	if session.AvgLeftPco != basetype.Sint8Invalid {
		v := int16(session.AvgLeftPco)
		data.AvgLeftPcoMm = &v
	}
	if session.AvgRightPco != basetype.Sint8Invalid {
		v := int16(session.AvgRightPco)
		data.AvgRightPcoMm = &v
	}
	// Power Phase arrays: []uint8, Scale: 0.7111111, fixed 2-element [start, end]
	if len(session.AvgLeftPowerPhase) >= 2 {
		if session.AvgLeftPowerPhase[0] != basetype.Uint8Invalid {
			v := float64(session.AvgLeftPowerPhase[0]) / 0.7111111
			data.AvgLeftPowerPhaseStartDeg = &v
		}
		if session.AvgLeftPowerPhase[1] != basetype.Uint8Invalid {
			v := float64(session.AvgLeftPowerPhase[1]) / 0.7111111
			data.AvgLeftPowerPhaseEndDeg = &v
		}
	}
	if len(session.AvgLeftPowerPhasePeak) >= 2 {
		if session.AvgLeftPowerPhasePeak[0] != basetype.Uint8Invalid {
			v := float64(session.AvgLeftPowerPhasePeak[0]) / 0.7111111
			data.AvgLeftPowerPhasePeakStartDeg = &v
		}
		if session.AvgLeftPowerPhasePeak[1] != basetype.Uint8Invalid {
			v := float64(session.AvgLeftPowerPhasePeak[1]) / 0.7111111
			data.AvgLeftPowerPhasePeakEndDeg = &v
		}
	}
	if len(session.AvgRightPowerPhase) >= 2 {
		if session.AvgRightPowerPhase[0] != basetype.Uint8Invalid {
			v := float64(session.AvgRightPowerPhase[0]) / 0.7111111
			data.AvgRightPowerPhaseStartDeg = &v
		}
		if session.AvgRightPowerPhase[1] != basetype.Uint8Invalid {
			v := float64(session.AvgRightPowerPhase[1]) / 0.7111111
			data.AvgRightPowerPhaseEndDeg = &v
		}
	}
	if len(session.AvgRightPowerPhasePeak) >= 2 {
		if session.AvgRightPowerPhasePeak[0] != basetype.Uint8Invalid {
			v := float64(session.AvgRightPowerPhasePeak[0]) / 0.7111111
			data.AvgRightPowerPhasePeakStartDeg = &v
		}
		if session.AvgRightPowerPhasePeak[1] != basetype.Uint8Invalid {
			v := float64(session.AvgRightPowerPhasePeak[1]) / 0.7111111
			data.AvgRightPowerPhasePeakEndDeg = &v
		}
	}

	// === FIT SDK — Power/Cadence by Position ===
	if len(session.AvgPowerPosition) > 0 {
		pp := make([]int32, 0, len(session.AvgPowerPosition))
		for _, v := range session.AvgPowerPosition {
			if v != basetype.Uint16Invalid {
				pp = append(pp, int32(v))
			}
		}
		if len(pp) > 0 {
			data.AvgPowerPositionW = pp
		}
	}
	if len(session.MaxPowerPosition) > 0 {
		pp := make([]int32, 0, len(session.MaxPowerPosition))
		for _, v := range session.MaxPowerPosition {
			if v != basetype.Uint16Invalid {
				pp = append(pp, int32(v))
			}
		}
		if len(pp) > 0 {
			data.MaxPowerPositionW = pp
		}
	}
	if len(session.AvgCadencePosition) > 0 {
		cp := make([]int16, 0, len(session.AvgCadencePosition))
		for _, v := range session.AvgCadencePosition {
			if v != basetype.Uint8Invalid {
				cp = append(cp, int16(v))
			}
		}
		if len(cp) > 0 {
			data.AvgCadencePosition = cp
		}
	}
	if len(session.MaxCadencePosition) > 0 {
		cp := make([]int16, 0, len(session.MaxCadencePosition))
		for _, v := range session.MaxCadencePosition {
			if v != basetype.Uint8Invalid {
				cp = append(cp, int16(v))
			}
		}
		if len(cp) > 0 {
			data.MaxCadencePosition = cp
		}
	}

	// === FIT SDK — Standing/Sitting ===
	if session.TimeStanding != basetype.Uint32Invalid {
		v := float64(session.TimeStanding) / 1000.0
		data.TimeStandingS = &v
	}
	if session.StandCount != basetype.Uint16Invalid {
		v := int32(session.StandCount)
		data.StandCount = &v
	}
}

func applySessionBikeDynamics(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — E-Bike ===
	if session.AvgLevMotorPower != basetype.Uint16Invalid {
		v := int32(session.AvgLevMotorPower)
		data.AvgLevMotorPowerW = &v
	}
	if session.MaxLevMotorPower != basetype.Uint16Invalid {
		v := int32(session.MaxLevMotorPower)
		data.MaxLevMotorPowerW = &v
	}
	if session.LevBatteryConsumption != basetype.Uint8Invalid {
		v := float64(session.LevBatteryConsumption) / 2.0
		data.LevBatteryConsumptionPct = &v
	}

	// === FIT SDK — MTB Grit/Flow (float32 → float64) ===
	if !math.IsNaN(float64(session.TotalGrit)) && session.TotalGrit != math.Float32frombits(basetype.Float32Invalid) {
		v := float64(session.TotalGrit)
		data.TotalGrit = &v
	}
	if !math.IsNaN(float64(session.TotalFlow)) && session.TotalFlow != math.Float32frombits(basetype.Float32Invalid) {
		v := float64(session.TotalFlow)
		data.TotalFlow = &v
	}
	if !math.IsNaN(float64(session.AvgGrit)) && session.AvgGrit != math.Float32frombits(basetype.Float32Invalid) {
		v := float64(session.AvgGrit)
		data.AvgGrit = &v
	}
	if !math.IsNaN(float64(session.AvgFlow)) && session.AvgFlow != math.Float32frombits(basetype.Float32Invalid) {
		v := float64(session.AvgFlow)
		data.AvgFlow = &v
	}

	// === FIT SDK — Jumps ===
	if session.JumpCount != basetype.Uint16Invalid {
		v := int32(session.JumpCount)
		data.JumpCount = &v
	}
}

func applySessionBallSports(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Ball Sports ===
	if session.MaxBallSpeed != basetype.Uint16Invalid {
		v := float64(session.MaxBallSpeed) / 100.0
		data.MaxBallSpeedMs = &v
	}
	if session.AvgBallSpeed != basetype.Uint16Invalid {
		v := float64(session.AvgBallSpeed) / 100.0
		data.AvgBallSpeedMs = &v
	}
	if session.PlayerScore != basetype.Uint16Invalid {
		v := int32(session.PlayerScore)
		data.PlayerScore = &v
	}
	if session.OpponentScore != basetype.Uint16Invalid {
		v := int32(session.OpponentScore)
		data.OpponentScore = &v
	}
	if session.OpponentName != basetype.StringInvalid && session.OpponentName != "" {
		data.OpponentName = &session.OpponentName
	}
}
