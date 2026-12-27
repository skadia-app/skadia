package fitimport

import (
	"math"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func applySessionDiveSummary(data *model.ActivityData, session *mesgdef.Session, diveSummary *mesgdef.DiveSummary) {
	// === FIT SDK — Diving ===
	if session.AvgDepth != basetype.Uint32Invalid {
		v := float64(session.AvgDepth) / 1000.0
		data.AvgDepthM = &v
	}
	if session.MaxDepth != basetype.Uint32Invalid {
		v := float64(session.MaxDepth) / 1000.0
		data.MaxDepthM = &v
	}
	if session.SurfaceInterval != basetype.Uint32Invalid {
		v := int32(session.SurfaceInterval)
		data.SurfaceIntervalS = &v
	}
	if session.DiveNumber != basetype.Uint32Invalid {
		v := int32(session.DiveNumber)
		data.DiveNumber = &v
	}
	if session.StartCns != basetype.Uint8Invalid {
		v := int16(session.StartCns)
		data.StartCnsPct = &v
	}
	if session.EndCns != basetype.Uint8Invalid {
		v := int16(session.EndCns)
		data.EndCnsPct = &v
	}
	if session.StartN2 != basetype.Uint16Invalid {
		v := int32(session.StartN2)
		data.StartN2Pct = &v
	}
	if session.EndN2 != basetype.Uint16Invalid {
		v := int32(session.EndN2)
		data.EndN2Pct = &v
	}
	if session.O2Toxicity != basetype.Uint16Invalid {
		v := int32(session.O2Toxicity)
		data.O2ToxicityOtu = &v
	}

	// DiveSummary (MesgNum 268) is the authoritative source for dive metadata on
	// Garmin Descent devices. Many dive FIT files omit the diving fields from the
	// Session message and only populate DiveSummary. Apply DiveSummary values as a
	// fallback (or override) for any field that is still nil after session parsing.
	if diveSummary != nil {
		if data.AvgDepthM == nil && diveSummary.AvgDepth != basetype.Uint32Invalid {
			v := diveSummary.AvgDepthScaled()
			data.AvgDepthM = &v
		}
		if data.MaxDepthM == nil && diveSummary.MaxDepth != basetype.Uint32Invalid {
			v := diveSummary.MaxDepthScaled()
			data.MaxDepthM = &v
		}
		if data.DiveNumber == nil && diveSummary.DiveNumber != basetype.Uint32Invalid {
			v := int32(diveSummary.DiveNumber)
			data.DiveNumber = &v
		}
		if data.SurfaceIntervalS == nil && diveSummary.SurfaceInterval != basetype.Uint32Invalid {
			v := int32(diveSummary.SurfaceInterval)
			data.SurfaceIntervalS = &v
		}
		if data.StartCnsPct == nil && diveSummary.StartCns != basetype.Uint8Invalid {
			v := int16(diveSummary.StartCns)
			data.StartCnsPct = &v
		}
		if data.EndCnsPct == nil && diveSummary.EndCns != basetype.Uint8Invalid {
			v := int16(diveSummary.EndCns)
			data.EndCnsPct = &v
		}
		if data.StartN2Pct == nil && diveSummary.StartN2 != basetype.Uint16Invalid {
			v := int32(diveSummary.StartN2)
			data.StartN2Pct = &v
		}
		if data.EndN2Pct == nil && diveSummary.EndN2 != basetype.Uint16Invalid {
			v := int32(diveSummary.EndN2)
			data.EndN2Pct = &v
		}
		if data.O2ToxicityOtu == nil && diveSummary.O2Toxicity != basetype.Uint16Invalid {
			v := int32(diveSummary.O2Toxicity)
			data.O2ToxicityOtu = &v
		}
	}
}

func applyDiveEquipment(data *model.ActivityData, diveSettingsMsg *mesgdef.DiveSettings, diveGasMsgs []*mesgdef.DiveGas) {
	// === FIT SDK — DiveSettings (MesgNum 258) ===
	if diveSettingsMsg != nil {
		ds := &model.DiveSettings{}
		if diveSettingsMsg.GfLow != basetype.Uint8Invalid {
			ds.GfLow = int(diveSettingsMsg.GfLow)
		}
		if diveSettingsMsg.GfHigh != basetype.Uint8Invalid {
			ds.GfHigh = int(diveSettingsMsg.GfHigh)
		}
		if diveSettingsMsg.WaterType != typedef.WaterTypeInvalid {
			ds.WaterType = diveSettingsMsg.WaterType.String()
		}
		if math.Float32bits(diveSettingsMsg.WaterDensity) != basetype.Float32Invalid {
			ds.WaterDensity = float64(diveSettingsMsg.WaterDensity)
		}
		if diveSettingsMsg.Model != typedef.TissueModelTypeInvalid {
			ds.DecoModel = diveSettingsMsg.Model.String()
		}
		if diveSettingsMsg.Po2Warn != basetype.Uint8Invalid {
			ds.Po2Warn = diveSettingsMsg.Po2WarnScaled()
		}
		if diveSettingsMsg.Po2Critical != basetype.Uint8Invalid {
			ds.Po2Critical = diveSettingsMsg.Po2CriticalScaled()
		}
		if diveSettingsMsg.Po2Deco != basetype.Uint8Invalid {
			ds.Po2Deco = diveSettingsMsg.Po2DecoScaled()
		}
		if diveSettingsMsg.SafetyStopEnabled < 2 {
			ds.SafetyStopEnabled = diveSettingsMsg.SafetyStopEnabled == 1
		}
		if diveSettingsMsg.SafetyStopTime != basetype.Uint16Invalid {
			ds.SafetyStopTimeS = new(int(diveSettingsMsg.SafetyStopTime))
		}
		if diveSettingsMsg.RepeatDiveInterval != basetype.Uint16Invalid {
			ds.RepeatDiveIntervalS = new(int(diveSettingsMsg.RepeatDiveInterval))
		}
		if diveSettingsMsg.CcrLowSetpoint != basetype.Uint8Invalid {
			ds.CcrLowSetpoint = diveSettingsMsg.CcrLowSetpointScaled()
		}
		if diveSettingsMsg.CcrLowSetpointDepth != basetype.Uint32Invalid {
			ds.CcrLowSetpointDepthM = diveSettingsMsg.CcrLowSetpointDepthScaled()
		}
		if diveSettingsMsg.CcrHighSetpoint != basetype.Uint8Invalid {
			ds.CcrHighSetpoint = diveSettingsMsg.CcrHighSetpointScaled()
		}
		if diveSettingsMsg.CcrHighSetpointDepth != basetype.Uint32Invalid {
			ds.CcrHighSetpointDepthM = diveSettingsMsg.CcrHighSetpointDepthScaled()
		}
		data.DiveSettings = ds
	}

	// === FIT SDK — DiveGas (MesgNum 259) ===
	for _, dg := range diveGasMsgs {
		gas := model.DiveGas{
			GasIndex: int(dg.MessageIndex),
		}
		if dg.HeliumContent != basetype.Uint8Invalid {
			gas.HeliumPct = int(dg.HeliumContent)
		}
		if dg.OxygenContent != basetype.Uint8Invalid {
			gas.OxygenPct = int(dg.OxygenContent)
		}
		if dg.Status != typedef.DiveGasStatusInvalid {
			gas.Status = dg.Status.String()
		}
		if dg.Mode != typedef.DiveGasModeInvalid {
			gas.Mode = dg.Mode.String()
		}
		data.DiveGases = append(data.DiveGases, gas)
	}
}

func applyDiveGasDerivedSport(data *model.ActivityData) error {
	if data == nil || data.SportType != "diving" {
		return nil
	}
	for _, g := range data.DiveGases {
		if g.Mode == "closed_circuit_diluent" {
			data.SubType = "ccr_diving"
			if err := normalizeParsedActivitySport(data); err != nil {
				return err
			}
			data.IsIndoor = data.IsIndoor || sport.IsIndoor(data.SportType, data.SubType)
			return nil
		}
	}
	return nil
}
