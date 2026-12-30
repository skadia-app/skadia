package garmin

import (
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (c *monitoringBCollector) addMonitoring(msg *proto.Message) {
	mon := mesgdef.NewMonitoring(msg)
	ts := c.clock.time(msg, mon.Timestamp16)
	if ts.IsZero() {
		c.unknownTime++
		return
	}
	s := model.MonitoringSample{
		UserID: c.userID,
		TS:     ts,
	}
	hasField := false

	// HeartRate (field 27, uint8)
	if mon.HeartRate != basetype.Uint8Invalid && mon.HeartRate > 0 {
		hr := int16(mon.HeartRate)
		s.HeartRate = &hr
		hasField = true
	}

	// ActivityType (field 5, byte→int16)
	if mon.ActivityType != typedef.ActivityTypeInvalid {
		at := int16(mon.ActivityType)
		s.ActivityType = &at
		hasField = true
	}

	// Intensity (field 28, uint8 RAW — NOT divided by scale 10)
	if mon.Intensity != basetype.Uint8Invalid {
		intensity := int16(mon.Intensity)
		s.Intensity = &intensity
		hasField = true
	}

	// Temperature (field 12, int16 /100)
	if mon.Temperature != basetype.Sint16Invalid {
		temp := float64(mon.Temperature) / 100.0
		s.TemperatureC = &temp
		hasField = true
	}

	// TemperatureMin (field 14, int16 /100)
	if mon.TemperatureMin != basetype.Sint16Invalid {
		temp := float64(mon.TemperatureMin) / 100.0
		s.TemperatureMinC = &temp
		hasField = true
	}

	// TemperatureMax (field 15, int16 /100)
	if mon.TemperatureMax != basetype.Sint16Invalid {
		temp := float64(mon.TemperatureMax) / 100.0
		s.TemperatureMaxC = &temp
		hasField = true
	}

	if hasField {
		c.legacyMonitoring = append(c.legacyMonitoring, s)
	}
}

func (c *monitoringBCollector) addLegacyStress(msg *proto.Message) {
	sl := mesgdef.NewStressLevel(msg)
	ts := sl.StressLevelTime // NOTE: use StressLevelTime, NOT Timestamp
	c.clock.observe(ts)
	if ts.IsZero() || ts.Before(minSaneTimestamp) {
		return
	}

	// Stress: field 0 (int16), only store 0-100; negative → NULL
	if sl.StressLevelValue != basetype.Sint16Invalid && sl.StressLevelValue >= 0 && sl.StressLevelValue <= 100 {
		stress := sl.StressLevelValue
		c.legacyStress = append(c.legacyStress, model.MonitoringSample{
			UserID: c.userID,
			TS:     ts,
			Stress: &stress,
		})
	}

	// Body Battery: undocumented field 3 (int8, 0-100). Field 2 is not
	// its change; it follows the stress.
	bbVal := msg.FieldValueByNum(3)
	if bbVal.Valid(basetype.Sint8) {
		bb := bbVal.Int8()
		if bb >= 0 && bb <= 100 {
			bbInt16 := int16(bb)
			c.legacyBB = append(c.legacyBB, model.MonitoringSample{
				UserID:      c.userID,
				TS:          ts,
				BodyBattery: &bbInt16,
			})
		}
	}
}

func (c *monitoringBCollector) addLegacyRespiration(msg *proto.Message) {
	rr := mesgdef.NewRespirationRate(msg)
	if rr.Timestamp.IsZero() || rr.Timestamp.Before(minSaneTimestamp) {
		return
	}
	raw := rr.RespirationRate
	// Special blank markers: -300, -200, -100, and basetype invalid
	if raw == basetype.Sint16Invalid || raw == -300 || raw == -200 || raw == -100 {
		return
	}
	scaled := float64(raw) / 100.0
	if scaled <= 0 || scaled > 100 {
		return
	}
	c.legacyResp = append(c.legacyResp, model.MonitoringSample{
		UserID:          c.userID,
		TS:              rr.Timestamp,
		RespirationRate: &scaled,
	})
}

func (c *monitoringBCollector) addLegacyOxygen(msg *proto.Message) {
	spo2 := mesgdef.NewSpo2Data(msg)
	if spo2.Timestamp.IsZero() || spo2.Timestamp.Before(minSaneTimestamp) {
		return
	}
	pct, confidence := oxygenReading(spo2.ReadingSpo2, spo2.ReadingConfidence)
	if pct == nil {
		return
	}
	sample := model.MonitoringSample{
		UserID:         c.userID,
		TS:             spo2.Timestamp,
		SpO2Pct:        pct,
		SpO2Confidence: confidence,
	}
	c.legacySpo2 = append(c.legacySpo2, sample)
}
