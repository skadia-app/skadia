package garmin

import (
	"time"

	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// monitoringBCollector retains source presence separately from valid samples:
// blank HSA stress, body battery and SpO2 still suppress their legacy readings.
type monitoringBCollector struct {
	userID           string
	clock            monitoringClock
	unknownTime      int
	resting          restingHR
	legacyMonitoring []model.MonitoringSample // msg 55
	legacyStress     []model.MonitoringSample // msg 227 stress
	legacyBB         []model.MonitoringSample // msg 227 body battery
	legacyResp       []model.MonitoringSample // msg 297
	legacySpo2       []model.MonitoringSample // msg 269
	hsaStress        []model.MonitoringSample // msg 306
	hsaBB            []model.MonitoringSample // msg 314
	hsaResp          []model.MonitoringSample // msg 307
	hsaHR            []model.MonitoringSample // msg 308
	hsaSpo2          []model.MonitoringSample // msg 305
	hsaWristT        []model.MonitoringSample // msg 409
	hasHsaStress     bool
	hasHsaBB         bool
	hasHsaSpo2       bool
}

func (c *monitoringBCollector) collect(msg *proto.Message, offsets fitOffsets, account *time.Location) {
	c.clock.observe(fitTimestamp(msg))
	switch msg.Num {
	case typedef.MesgNumMonitoringInfo, typedef.MesgNumTimestampCorrelation:
		c.clock.set(msg)
	case typedef.MesgNumMonitoring:
		c.addMonitoring(msg)
	case typedef.MesgNumStressLevel:
		c.addLegacyStress(msg)
	case typedef.MesgNumHsaStressData:
		c.addHSAStress(msg)
	case typedef.MesgNumRespirationRate:
		c.addLegacyRespiration(msg)
	case typedef.MesgNumHsaRespirationData:
		c.addHSARespiration(msg)
	case typedef.MesgNumHsaHeartRateData:
		c.addHSAHeartRate(msg)
	case typedef.MesgNumHsaBodyBatteryData:
		c.addHSABodyBattery(msg)
	case typedef.MesgNumHsaWristTemperatureData:
		c.addHSAWristTemperature(msg)
	case typedef.MesgNumSpo2Data:
		c.addLegacyOxygen(msg)
	case typedef.MesgNumHsaSpo2Data:
		c.addHSAOxygen(msg)
	case typedef.MesgNumMonitoringHrData:
		c.resting.add(msg, offsets, account)
	}
}

func (c *monitoringBCollector) samples() []model.MonitoringSample {
	merged := samplesByTime{}
	mergeSamples := merged.add

	// The first value of a field wins: HSA HR before that of monitoring (msg 55).
	mergeSamples(c.hsaHR)
	mergeSamples(c.legacyMonitoring)
	mergeSamples(c.hsaWristT)

	// Stress: prefer HSA if present, else legacy
	if c.hasHsaStress {
		mergeSamples(c.hsaStress)
	} else {
		mergeSamples(c.legacyStress)
	}

	// Body Battery: prefer HSA if present, else legacy (from msg 227)
	if c.hasHsaBB {
		mergeSamples(c.hsaBB)
	} else {
		mergeSamples(c.legacyBB)
	}

	// Respiration: HSA replaces legacy (no flag needed — HSA is always preferred)
	if len(c.hsaResp) > 0 {
		mergeSamples(c.hsaResp)
	} else {
		mergeSamples(c.legacyResp)
	}

	// SpO2: prefer HSA if present, else legacy
	if c.hasHsaSpo2 {
		mergeSamples(c.hsaSpo2)
	} else {
		mergeSamples(c.legacySpo2)
	}

	return merged.sorted()
}
