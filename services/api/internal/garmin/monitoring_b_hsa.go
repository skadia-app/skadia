package garmin

import (
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (c *monitoringBCollector) addHSAStress(msg *proto.Message) {
	hsa := mesgdef.NewHsaStressData(msg)
	if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
		return
	}
	c.hasHsaStress = true
	interval := hsaInterval(hsa.ProcessingInterval)
	for i, v := range hsa.StressLevel {
		// Negative values are blanks/errors: -1 off wrist, -2 motion, -3 not enough data,
		// -4 recovering, -5 unidentified, -16 blank → all NULL
		if v < 0 || v > 100 {
			continue
		}
		ts := hsa.Timestamp.Add(time.Duration(i) * interval)
		if ts.Before(minSaneTimestamp) {
			continue
		}
		stress := int16(v)
		c.hsaStress = append(c.hsaStress, model.MonitoringSample{
			UserID: c.userID,
			TS:     ts,
			Stress: &stress,
		})
	}
}

func (c *monitoringBCollector) addHSARespiration(msg *proto.Message) {
	hsa := mesgdef.NewHsaRespirationData(msg)
	if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
		return
	}
	interval := hsaInterval(hsa.ProcessingInterval)
	for i, raw := range hsa.RespirationRate {
		// Blanks: raw 240, 25200, 25300, 25400, 25500, and basetype.Sint16Invalid(32767)
		if raw == basetype.Sint16Invalid || raw == 240 || raw == 25200 || raw == 25300 || raw == 25400 || raw == 25500 {
			continue
		}
		ts := hsa.Timestamp.Add(time.Duration(i) * interval)
		if ts.Before(minSaneTimestamp) {
			continue
		}
		scaled := float64(raw) / 100.0
		if scaled <= 0 || scaled > 100 {
			continue
		}
		c.hsaResp = append(c.hsaResp, model.MonitoringSample{
			UserID:          c.userID,
			TS:              ts,
			RespirationRate: &scaled,
		})
	}
}

func (c *monitoringBCollector) addHSAHeartRate(msg *proto.Message) {
	hsa := mesgdef.NewHsaHeartRateData(msg)
	if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
		return
	}
	// Status: 0=SEARCHING, 1=LOCKED. Only import if locked.
	if hsa.Status != 1 {
		return
	}
	interval := hsaInterval(hsa.ProcessingInterval)
	for i, hr := range hsa.HeartRate {
		if hr == 0 || hr == basetype.Uint8Invalid { // no reading
			continue
		}
		ts := hsa.Timestamp.Add(time.Duration(i) * interval)
		if ts.Before(minSaneTimestamp) {
			continue
		}
		hrVal := int16(hr)
		c.hsaHR = append(c.hsaHR, model.MonitoringSample{
			UserID:    c.userID,
			TS:        ts,
			HeartRate: &hrVal,
		})
	}
}

func (c *monitoringBCollector) addHSABodyBattery(msg *proto.Message) {
	hsa := mesgdef.NewHsaBodyBatteryData(msg)
	if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
		return
	}
	c.hasHsaBB = true
	interval := hsaInterval(hsa.ProcessingInterval)
	for i, v := range hsa.Level {
		// Blank: -16 → NULL. Valid range: 0-100.
		if v == -16 || v < 0 || v > 100 {
			continue
		}
		ts := hsa.Timestamp.Add(time.Duration(i) * interval)
		if ts.Before(minSaneTimestamp) {
			continue
		}
		bb := int16(v)
		c.hsaBB = append(c.hsaBB, model.MonitoringSample{
			UserID:      c.userID,
			TS:          ts,
			BodyBattery: &bb,
		})
	}
}

func (c *monitoringBCollector) addHSAWristTemperature(msg *proto.Message) {
	hsa := mesgdef.NewHsaWristTemperatureData(msg)
	if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
		return
	}
	interval := hsaInterval(hsa.ProcessingInterval)
	for i, raw := range hsa.Value {
		if raw == basetype.Uint16Invalid {
			continue
		}
		ts := hsa.Timestamp.Add(time.Duration(i) * interval)
		if ts.Before(minSaneTimestamp) {
			continue
		}
		tempC := float64(raw) / 1000.0
		c.hsaWristT = append(c.hsaWristT, model.MonitoringSample{
			UserID:            c.userID,
			TS:                ts,
			WristTemperatureC: &tempC,
		})
	}
}

func (c *monitoringBCollector) addHSAOxygen(msg *proto.Message) {
	hsa := mesgdef.NewHsaSpo2Data(msg)
	if hsa.Timestamp.IsZero() || hsa.Timestamp.Before(minSaneTimestamp) {
		return
	}
	c.hasHsaSpo2 = true
	interval := hsaInterval(hsa.ProcessingInterval)
	for i, reading := range hsa.ReadingSpo2 {
		pct, confidence := oxygenReading(reading, confidenceAt(hsa.Confidence, i))
		if pct == nil {
			continue
		}
		ts := hsa.Timestamp.Add(time.Duration(i) * interval)
		if ts.Before(minSaneTimestamp) {
			continue
		}
		sample := model.MonitoringSample{
			UserID:         c.userID,
			TS:             ts,
			SpO2Pct:        pct,
			SpO2Confidence: confidence,
		}
		c.hsaSpo2 = append(c.hsaSpo2, sample)
	}
}
