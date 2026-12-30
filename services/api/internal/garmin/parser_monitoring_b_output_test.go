package garmin

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestDecodeMonitoringBCompleteFixtureOutput(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		file  string
		count int
	}{
		{"sample_type32_monitoring_b.fit", 2},
		{"sample_type32_monitoring_b_large.fit", 8},
	} {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile("testdata/" + tc.file)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeMonitoringB(raw, "synthetic-user", time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			want := parsedMonitoringBData{FileTS: start}
			for i := range tc.count {
				want.Samples = append(want.Samples, model.MonitoringSample{
					UserID: "synthetic-user", TS: start.Add(time.Duration(i) * time.Minute),
					HeartRate: new(int16(60 + i)), Stress: new(int16(20 + i)), BodyBattery: new(int16(50 + i)),
					RespirationRate: new(float64(1500+i*10) / 100),
				})
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("complete output = %s, want %s", asJSON(t, got), asJSON(t, want))
			}
		})
	}
}

func TestDecodeMonitoringBCompleteMixedSources(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	messages := syntheticMonitoringBFIT(false)
	mon := mesgdef.NewMonitoring(nil)
	mon.Timestamp = start
	mon.ActivityType = 1
	mon.Intensity = 0
	mon.Temperature, mon.TemperatureMin, mon.TemperatureMax = 2100, 1900, 2300
	hr := mesgdef.NewHsaHeartRateData(nil)
	hr.Timestamp, hr.Status, hr.ProcessingInterval = start, 1, 30
	hr.HeartRate = []uint8{80, 0, basetype.Uint8Invalid, 81}
	stress := mesgdef.NewHsaStressData(nil)
	stress.Timestamp, stress.ProcessingInterval = start, 30
	stress.StressLevel = []int8{0, -16, 100, 101}
	battery := mesgdef.NewHsaBodyBatteryData(nil)
	battery.Timestamp, battery.ProcessingInterval = start, 30
	battery.Level = []int8{100, -16, 0, 101}
	resp := mesgdef.NewHsaRespirationData(nil)
	resp.Timestamp, resp.ProcessingInterval = start, 30
	resp.RespirationRate = []int16{1800, 240, 2000, basetype.Sint16Invalid}
	oxygen := mesgdef.NewHsaSpo2Data(nil)
	oxygen.Timestamp, oxygen.ProcessingInterval = start, 30
	oxygen.ReadingSpo2, oxygen.Confidence = []uint8{98, 240, 96}, []uint8{0, 90}
	wrist := mesgdef.NewHsaWristTemperatureData(nil)
	wrist.Timestamp, wrist.ProcessingInterval = start, 30
	wrist.Value = []uint16{32000, basetype.Uint16Invalid, 33000}
	resting := mesgdef.NewMonitoringHrData(nil)
	resting.Timestamp, resting.CurrentDayRestingHeartRate, resting.RestingHeartRate = start, 45, 48
	messages = append(messages, mon.ToMesg(nil), hr.ToMesg(nil), stress.ToMesg(nil), battery.ToMesg(nil), resp.ToMesg(nil), oxygen.ToMesg(nil), wrist.ToMesg(nil), resting.ToMesg(nil))
	raw, err := encodeSyntheticFIT(messages)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeMonitoringB(raw, "synthetic-user", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	want := parsedMonitoringBData{
		FileTS: start,
		RestingHR: restingHR{
			Daily:  map[string]restingHRReading{"2026-01-01": {Value: 45, TS: start}},
			Mean7d: map[string]restingHRReading{"2026-01-01": {Value: 48, TS: start}},
		},
		Samples: []model.MonitoringSample{
			{UserID: "synthetic-user", TS: start, HeartRate: new(int16(80)), ActivityType: new(int16(1)), Intensity: new(int16(0)), TemperatureC: new(21.0), TemperatureMinC: new(19.0), TemperatureMaxC: new(23.0), Stress: new(int16(0)), BodyBattery: new(int16(100)), RespirationRate: new(18.0), SpO2Pct: new(int16(98)), SpO2Confidence: new(int16(0)), WristTemperatureC: new(32.0)},
			{UserID: "synthetic-user", TS: start.Add(time.Minute), HeartRate: new(int16(61)), Stress: new(int16(100)), BodyBattery: new(int16(0)), RespirationRate: new(20.0), SpO2Pct: new(int16(96)), WristTemperatureC: new(33.0)},
			{UserID: "synthetic-user", TS: start.Add(90 * time.Second), HeartRate: new(int16(81))},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("complete output = %s, want %s", asJSON(t, got), asJSON(t, want))
	}
}

func TestDecodeMonitoringBEmptySamplesPreserveFileTime(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	raw, err := encodeSyntheticFIT([]proto.Message{monitoringAnchor(start)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeMonitoringB(raw, "synthetic-user", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := parsedMonitoringBData{FileTS: start, Samples: []model.MonitoringSample{}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("complete output = %#v, want %#v", got, want)
	}
}
