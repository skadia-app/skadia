package garmin

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
)

// TestSyntheticMonitoringB_BodyBattery parses a synthetic monitoring_b FIT file and validates
// that Body Battery values are correctly extracted from
// undocumented msg 227 field 3 (int8, 0-100).
func TestSyntheticMonitoringB_BodyBattery(t *testing.T) {
	data, err := os.ReadFile("testdata/sample_type32_monitoring_b_large.fit")
	if err != nil {
		t.Skip("test fixture not available:", err)
	}

	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	var stressCount, bbCount, bbDeltaCount, hrCount, respCount int
	var bbMin, bbMax int8

	bbMin = 127
	bbMax = -128

	for i := range fit.Messages {
		msg := &fit.Messages[i]

		switch msg.Num {
		case typedef.MesgNumStressLevel: // 227
			sl := mesgdef.NewStressLevel(msg)

			// Stress: check filtering
			if sl.StressLevelValue != basetype.Sint16Invalid && sl.StressLevelValue >= 0 && sl.StressLevelValue <= 100 {
				stressCount++
			}

			// Body Battery: undocumented field 3, int8
			if bbVal := msg.FieldValueByNum(3); bbVal.Valid(basetype.Sint8) {
				bb := bbVal.Int8()
				if bb >= 0 && bb <= 100 {
					bbCount++
					if bb < bbMin {
						bbMin = bb
					}
					if bb > bbMax {
						bbMax = bb
					}
				}
			}

			// Body Battery Delta: undocumented field 2, int8
			if deltaVal := msg.FieldValueByNum(2); deltaVal.Valid(basetype.Sint8) {
				bbDeltaCount++
			}

		case typedef.MesgNumMonitoring: // 55
			mon := mesgdef.NewMonitoring(msg)
			if mon.HeartRate != basetype.Uint8Invalid && mon.HeartRate > 0 {
				hrCount++
			}

		case typedef.MesgNumRespirationRate: // 297
			rr := mesgdef.NewRespirationRate(msg)
			if rr.RespirationRate != basetype.Sint16Invalid &&
				rr.RespirationRate != -300 && rr.RespirationRate != -200 && rr.RespirationRate != -100 {
				respCount++
			}
		}
	}

	t.Logf("Synthetic monitoring_b parse results:")
	t.Logf("  Stress samples (0-100): %d", stressCount)
	t.Logf("  Body Battery samples:   %d (range %d-%d)", bbCount, bbMin, bbMax)
	t.Logf("  Body Battery deltas:    %d", bbDeltaCount)
	t.Logf("  Heart Rate samples:     %d", hrCount)
	t.Logf("  Respiration samples:    %d", respCount)

	if stressCount == 0 {
		t.Error("expected non-zero stress samples from synthetic monitoring_b file")
	}
	if bbCount == 0 {
		t.Error("expected non-zero Body Battery samples from synthetic monitoring_b file (msg 227 field 3)")
	}
	if bbMin < 0 || bbMax > 100 {
		t.Errorf("Body Battery out of range: min=%d, max=%d (expected 0-100)", bbMin, bbMax)
	}
	if hrCount == 0 {
		t.Error("expected non-zero heart rate samples from synthetic monitoring_b file")
	}
}

// TestSyntheticMonitoringB_MessageCoverage checks that the synthetic fixture keeps
// the message families needed by the monitoring parser.
func TestSyntheticMonitoringB_MessageCoverage(t *testing.T) {
	data, err := os.ReadFile("testdata/sample_type32_monitoring_b_large.fit")
	if err != nil {
		t.Skip("test fixture not available:", err)
	}

	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	msgCounts := map[typedef.MesgNum]int{}
	for i := range fit.Messages {
		msgCounts[fit.Messages[i].Num]++
	}

	t.Logf("Message type distribution in synthetic monitoring_b:")
	hsaTypes := map[typedef.MesgNum]string{
		55: "Monitoring", 227: "StressLevel", 297: "RespirationRate",
		211: "MonitoringHrData",
		306: "HsaStressData", 307: "HsaRespirationData", 308: "HsaHeartRateData",
		314: "HsaBodyBatteryData", 305: "HsaSpo2Data", 409: "HsaWristTemperatureData",
	}
	for num, name := range hsaTypes {
		if count, ok := msgCounts[num]; ok {
			t.Logf("  msg %3d (%s): %d", num, name, count)
		}
	}

	// At minimum, a monitoring_b file must have msg 55 or msg 227
	if msgCounts[55] == 0 && msgCounts[227] == 0 {
		t.Error("expected at least msg 55 (Monitoring) or msg 227 (StressLevel)")
	}
}

// TestSyntheticHRVNight_TrainingReadiness imports the readiness message (369) of
// a synthetic metrics file, which writes its fields as signed 16-bit numbers.
func TestSyntheticHRVNight_TrainingReadiness(t *testing.T) {
	data, err := os.ReadFile("testdata/sample_type44_hrv_night_large.fit")
	if err != nil {
		t.Fatal(err)
	}
	got := parseMetricsFIT(data, "user-1", time.UTC)
	if got == nil || len(got.TrainingReadiness) != 1 {
		t.Fatalf("readiness = %s", asJSON(t, got))
	}
	r := got.TrainingReadiness[0]
	if r.Score == nil || *r.Score != 72 || r.SleepScore != nil || r.SleepHistoryFactorPct == nil || *r.SleepHistoryFactorPct != 91 {
		t.Errorf("readiness = %s", asJSON(t, r))
	}
}

// TestSyntheticSleep_Levels parses a synthetic sleep FIT file and validates SleepLevel extraction.
func TestSyntheticSleep_Levels(t *testing.T) {
	data, err := os.ReadFile("testdata/sample_type49_sleep.fit")
	if err != nil {
		t.Skip("test fixture not available:", err)
	}

	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	var sleepLevelCount, assessmentCount, eventCount int
	levelDist := map[uint8]int{}

	for i := range fit.Messages {
		msg := &fit.Messages[i]
		switch msg.Num {
		case typedef.MesgNumSleepLevel: // 275
			sl := mesgdef.NewSleepLevel(msg)
			if sl.SleepLevel != typedef.SleepLevelInvalid && sl.SleepLevel <= 4 {
				sleepLevelCount++
				levelDist[uint8(sl.SleepLevel)]++
			}
		case typedef.MesgNumSleepAssessment: // 346
			assessmentCount++
		case typedef.MesgNumEvent: // 21
			evtType := msg.FieldValueByNum(0)
			if evtType.Valid(basetype.Uint8) && evtType.Uint8() == 74 {
				eventCount++
			}
		}
	}

	t.Logf("Synthetic sleep file parse results:")
	t.Logf("  SleepLevel entries: %d", sleepLevelCount)
	t.Logf("  SleepAssessment: %d", assessmentCount)
	t.Logf("  Sleep Events (74): %d", eventCount)
	names := map[uint8]string{0: "unmeasurable", 1: "awake", 2: "light", 3: "deep", 4: "rem"}
	for level, count := range levelDist {
		t.Logf("    Level %d (%s): %d", level, names[level], count)
	}

	if sleepLevelCount == 0 {
		t.Error("expected non-zero SleepLevel entries from synthetic sleep file")
	}
}

// TestSyntheticSpO2_Snapshots parses a synthetic SpO2 FIT file.
func TestSyntheticSpO2_Snapshots(t *testing.T) {
	data, err := os.ReadFile("testdata/sample_type58_spo2.fit")
	if err != nil {
		t.Skip("test fixture not available:", err)
	}

	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	var std269, hsa305, proprietary318 int
	for i := range fit.Messages {
		switch fit.Messages[i].Num {
		case typedef.MesgNumSpo2Data:
			std269++
		case 305:
			hsa305++
		case 318:
			proprietary318++
		}
	}

	t.Logf("Synthetic SpO2 file message distribution:")
	t.Logf("  Standard Spo2Data (269): %d", std269)
	t.Logf("  HSA Spo2Data (305): %d", hsa305)
	t.Logf("  Proprietary (318): %d (skipped by parser)", proprietary318)

	if std269 == 0 && hsa305 == 0 {
		t.Log("No standard SpO2 messages — file may only contain proprietary msg 318")
	}
}
