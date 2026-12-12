package handler

import (
	"bytes"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

// reprocessFITStart is a synthetic anchor time for the reprocess parse tests.
var reprocessFITStart = time.Date(2021, 3, 7, 9, 0, 0, 0, time.UTC)

// encodeReprocessFIT builds a synthetic FIT file with heart-rate-only records
// every 10 s over 40 minutes and one 20-minute session per sport, back to back.
func encodeReprocessFIT(t *testing.T, sports ...typedef.Sport) []byte {
	t.Helper()
	return encodeReprocessProfiles(t, nil, sports...)
}

func encodeReprocessProfiles(t *testing.T, profiles []typedef.SubSport, sports ...typedef.Sport) []byte {
	t.Helper()
	return encodeReprocessRecorderFIT(t, "", profiles, sports...)
}

func encodeReprocessRecorderFIT(t *testing.T, name string, profiles []typedef.SubSport, sports ...typedef.Sport) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = reprocessFITStart
	if name != "" {
		fileID.ProductName = name
		fileID.Product = 65535
		fileID.SerialNumber = 12345
	}

	msgs := []proto.Message{fileID.ToMesg(nil)}
	for off := time.Duration(0); off <= 40*time.Minute; off += 10 * time.Second {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = reprocessFITStart.Add(off)
		rec.HeartRate = 120
		msgs = append(msgs, rec.ToMesg(nil))
	}
	for i, sp := range sports {
		s := mesgdef.NewSession(nil)
		s.StartTime = reprocessFITStart.Add(time.Duration(i) * 20 * time.Minute)
		s.Timestamp = s.StartTime.Add(20 * time.Minute)
		s.Sport = sp
		if i < len(profiles) {
			s.SubSport = profiles[i]
		}
		s.TotalElapsedTime = uint32((20 * time.Minute).Milliseconds())
		s.TotalTimerTime = uint32((20 * time.Minute).Milliseconds())
		s.TotalDistance = 600000 // 6 km
		msgs = append(msgs, s.ToMesg(nil))
	}
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

func TestRecomputeDeviceScopeParsesExportedModels(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"devices"})
	if err != nil {
		t.Fatal(err)
	}
	flags := buildRecomputeScopeFlags(scope)
	if !flags.doDevices || flags.doSensors || flags.doStage1 || flags.doMetrics || flags.doStreams {
		t.Fatalf("unexpected device scope: %+v", flags)
	}
	if sensors := buildRecomputeScopeFlags(map[string]bool{"sensors": true}); !sensors.doSensors || sensors.doDevices {
		t.Fatalf("unexpected sensor scope: %+v", sensors)
	}
	if all := buildRecomputeScopeFlags(nil); !all.doSensors || !all.doDevices {
		t.Fatalf("unexpected default scope: %+v", all)
	}
	for _, name := range []string{"Example A", "Example B"} {
		data, err := parseFITForReprocess(encodeReprocessRecorderFIT(t, name, nil, typedef.SportCycling), "example.fit")
		if err != nil {
			t.Fatal(err)
		}
		d := data.RecordingDevice
		if d == nil || d.ProductID != 65535 || d.SerialNumber != nil || d.ProductName != name || data.SourceDevice != name {
			t.Fatalf("recorder for %s: %+v", name, d)
		}
	}
}

// A same-sport multi-session file is imported as one merged activity, so the
// reprocess must re-parse it as one too instead of keeping only the first
// session's totals.
func TestParseFITForReprocessMergesSameSportSessions(t *testing.T) {
	data, err := parseFITForReprocess(encodeReprocessFIT(t, typedef.SportCycling, typedef.SportCycling), "merged.fit")
	if err != nil {
		t.Fatalf("parseFITForReprocess: %v", err)
	}
	if data.ElapsedTimeS != 2400 {
		t.Errorf("ElapsedTimeS = %d, want 2400", data.ElapsedTimeS)
	}
	if data.DistanceM != 12000 {
		t.Errorf("DistanceM = %v, want 12000", data.DistanceM)
	}
	if want := reprocessFITStart.Add(40 * time.Minute); !data.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", data.EndedAt, want)
	}
}

func TestParseFITForReprocessPreservesLegacyMergedProfiles(t *testing.T) {
	raw := encodeReprocessProfiles(t, []typedef.SubSport{typedef.SubSportMountain, typedef.SubSportEBikeFitness},
		typedef.SportCycling, typedef.SportCycling)
	got, err := parseFITForReprocess(raw, "profiles.fit")
	if err != nil {
		t.Fatal(err)
	}
	if got.ElapsedTimeS != 2400 || got.DistanceM != 12000 || got.SubType != "mountain" || got.IsElectric {
		t.Errorf("legacy activity changed: elapsed=%d distance=%v subtype=%q electric=%v",
			got.ElapsedTimeS, got.DistanceM, got.SubType, got.IsElectric)
	}
}

// Single-session files parse as before; a multisport file, which the import
// splits into several activities, keeps the single-session parse.
func TestParseFITForReprocessKeepsOtherFiles(t *testing.T) {
	single, err := parseFITForReprocess(encodeReprocessFIT(t, typedef.SportCycling), "single.fit")
	if err != nil {
		t.Fatalf("single: %v", err)
	}
	if single.DistanceM != 6000 || single.SportType != "cycling" {
		t.Errorf("single = %v m %q, want 6000 m cycling", single.DistanceM, single.SportType)
	}

	multi, err := parseFITForReprocess(encodeReprocessFIT(t, typedef.SportRunning, typedef.SportCycling), "multisport.fit")
	if err != nil {
		t.Fatalf("multisport: %v", err)
	}
	if multi.DistanceM != 6000 || multi.SportType != "running" {
		t.Errorf("multisport = %v m %q, want the first session (6000 m running)", multi.DistanceM, multi.SportType)
	}
}
