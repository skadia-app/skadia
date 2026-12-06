package fitimport

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

func TestExtractDeveloperFieldDefs_BasicFields(t *testing.T) {
	appID := []byte{0x01, 0x02, 0x03, 0x04}

	devDataIds := []*mesgdef.DeveloperDataId{
		{
			DeveloperDataIndex: 0,
			ApplicationId:      appID,
			ManufacturerId:     typedef.ManufacturerInvalid,
		},
	}

	fieldDescs := []*mesgdef.FieldDescription{
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 1,
			FieldName:             []string{"stryd_power"},
			Units:                 []string{"watts"},
			NativeMesgNum:         typedef.MesgNumInvalid,
			NativeFieldNum:        basetype.Uint8Invalid,
			FitBaseTypeId:         basetype.BaseType(0), // enum
			Scale:                 10,
			Offset:                basetype.Sint8Invalid,
		},
	}

	result := ExtractDeveloperFieldDefs(devDataIds, fieldDescs)
	if len(result) != 1 {
		t.Fatalf("expected 1 field def, got %d", len(result))
	}

	def := result[0]

	// FieldName
	if def.FieldName != "stryd_power" {
		t.Errorf("FieldName: got %q, want 'stryd_power'", def.FieldName)
	}

	// ApplicationID
	if len(def.ApplicationID) != 4 || def.ApplicationID[0] != 0x01 {
		t.Errorf("ApplicationID: got %v, want [01 02 03 04]", def.ApplicationID)
	}

	// DeveloperDataIndex
	if def.DeveloperDataIndex != 0 {
		t.Errorf("DeveloperDataIndex: got %d, want 0", def.DeveloperDataIndex)
	}

	// FieldDefinitionNumber
	if def.FieldDefinitionNumber != 1 {
		t.Errorf("FieldDefinitionNumber: got %d, want 1", def.FieldDefinitionNumber)
	}

	// Units
	if def.Units == nil || *def.Units != "watts" {
		t.Errorf("Units: got %v, want 'watts'", def.Units)
	}

	// Scale
	if def.Scale == nil || *def.Scale != 10 {
		t.Errorf("Scale: got %v, want 10", def.Scale)
	}

	// Offset should be nil (invalid)
	if def.Offset != nil {
		t.Errorf("Offset: expected nil, got %v", *def.Offset)
	}

	// NativeMesgNum should be nil (invalid)
	if def.NativeMesgNum != nil {
		t.Errorf("NativeMesgNum: expected nil, got %v", *def.NativeMesgNum)
	}

	// NativeFieldNum should be nil (invalid)
	if def.NativeFieldNum != nil {
		t.Errorf("NativeFieldNum: expected nil, got %v", *def.NativeFieldNum)
	}
}

func TestExtractDeveloperFieldDefs_EmptyInput(t *testing.T) {
	result := ExtractDeveloperFieldDefs(nil, nil)
	if result != nil {
		t.Errorf("expected nil for empty input, got %v", result)
	}
}

func TestExtractDeveloperFieldDefs_InvalidFieldSkipped(t *testing.T) {
	fieldDescs := []*mesgdef.FieldDescription{
		{
			DeveloperDataIndex:    basetype.Uint8Invalid, // invalid → skip
			FieldDefinitionNumber: 0,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: basetype.Uint8Invalid, // invalid → skip
		},
	}

	result := ExtractDeveloperFieldDefs(nil, fieldDescs)
	if len(result) != 0 {
		t.Errorf("expected 0 defs for invalid fields, got %d", len(result))
	}
}

func TestExtractDeveloperFieldDefs_MultipleFieldNames(t *testing.T) {
	fieldDescs := []*mesgdef.FieldDescription{
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 2,
			FieldName:             []string{"running", "_", "power"},
			Units:                 nil,
			NativeMesgNum:         typedef.MesgNumInvalid,
			NativeFieldNum:        basetype.Uint8Invalid,
			FitBaseTypeId:         255, // invalid → no FitBaseType
			Scale:                 basetype.Uint8Invalid,
			Offset:                basetype.Sint8Invalid,
		},
	}

	result := ExtractDeveloperFieldDefs(nil, fieldDescs)
	if len(result) != 1 {
		t.Fatalf("expected 1 def, got %d", len(result))
	}

	// FieldName should be concatenated
	if result[0].FieldName != "running_power" {
		t.Errorf("FieldName: got %q, want 'running_power'", result[0].FieldName)
	}

	// Units should be nil
	if result[0].Units != nil {
		t.Errorf("Units: expected nil, got %v", *result[0].Units)
	}

	// FitBaseType should be nil (255)
	if result[0].FitBaseType != nil {
		t.Errorf("FitBaseType: expected nil, got %v", *result[0].FitBaseType)
	}

	// Scale should be nil (invalid)
	if result[0].Scale != nil {
		t.Errorf("Scale: expected nil, got %v", *result[0].Scale)
	}
}

func TestParseFIT_SuuntoSessionDeveloperFields_ScaledUint16(t *testing.T) {
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	appID := []byte("SuuntoFitExport1")

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerSuunto
	fileID.TimeCreated = base

	ddi := mesgdef.NewDeveloperDataId(nil)
	ddi.DeveloperDataIndex = 0
	ddi.ApplicationId = appID

	fdRec := mesgdef.NewFieldDescription(nil)
	fdRec.DeveloperDataIndex = 0
	fdRec.FieldDefinitionNumber = 1
	fdRec.FieldName = []string{"recovery_time"}
	fdRec.Units = []string{"s"}
	fdRec.FitBaseTypeId = basetype.Uint32
	fdRec.Scale = 1

	fdEpoc := mesgdef.NewFieldDescription(nil)
	fdEpoc.DeveloperDataIndex = 0
	fdEpoc.FieldDefinitionNumber = 4
	fdEpoc.FieldName = []string{"peak_epoc"}
	fdEpoc.Units = []string{"l/kg"}
	fdEpoc.FitBaseTypeId = basetype.Uint16
	fdEpoc.Scale = 10

	fdVO2 := mesgdef.NewFieldDescription(nil)
	fdVO2.DeveloperDataIndex = 0
	fdVO2.FieldDefinitionNumber = 9
	fdVO2.FieldName = []string{"estimated_vo2_max"}
	fdVO2.Units = []string{"ml/min/kg"}
	fdVO2.FitBaseTypeId = basetype.Uint16
	fdVO2.Scale = 10

	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = base.Add(10 * time.Second)
	rec.HeartRate = 150

	sess := mesgdef.NewSession(nil)
	sess.Sport = typedef.SportRunning
	sess.StartTime = base
	sess.Timestamp = base.Add(time.Hour)
	sess.TotalElapsedTime = 3_600_000
	sess.TotalTimerTime = 3_600_000
	sess.SetDeveloperFields(
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 1, Value: proto.Uint32(86400)}, // 24.0 h
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 4, Value: proto.Uint16(1619)},  // 161.9
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 9, Value: proto.Uint16(540)},   // 54.0
	)

	act := mesgdef.NewActivity(nil)
	act.Timestamp = base.Add(time.Hour)
	act.NumSessions = 1
	act.Type = typedef.ActivityManual

	var buf bytes.Buffer
	enc := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2))
	if err := enc.Encode(&proto.FIT{
		Messages: []proto.Message{
			fileID.ToMesg(nil),
			ddi.ToMesg(nil),
			fdRec.ToMesg(nil),
			fdEpoc.ToMesg(nil),
			fdVO2.ToMesg(nil),
			rec.ToMesg(nil),
			sess.ToMesg(nil),
			act.ToMesg(nil),
		},
	}); err != nil {
		t.Fatalf("encode Suunto FIT: %v", err)
	}

	ad, err := ParseFIT(bytes.NewReader(buf.Bytes()), "suunto_uint16.fit")
	if err != nil {
		t.Fatalf("ParseFIT failed: %v", err)
	}

	if ad.SuuntoVO2max == nil || math.Abs(*ad.SuuntoVO2max-54.0) > 1e-6 {
		t.Errorf("SuuntoVO2max = %v, want 54.0", ad.SuuntoVO2max)
	}
	if ad.SuuntoPeakEPOC == nil || math.Abs(*ad.SuuntoPeakEPOC-161.9) > 1e-6 {
		t.Errorf("SuuntoPeakEPOC = %v, want 161.9", ad.SuuntoPeakEPOC)
	}
	if ad.SuuntoRecoveryTimeH == nil || math.Abs(*ad.SuuntoRecoveryTimeH-24.0) > 1e-6 {
		t.Errorf("SuuntoRecoveryTimeH = %v, want 24.0", ad.SuuntoRecoveryTimeH)
	}
}

func TestParseFIT_SuuntoSessionDeveloperFields_Float32AndInvalidSentinel(t *testing.T) {
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	appID := []byte("SuuntoFitExport1")

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerSuunto
	fileID.TimeCreated = base

	ddi := mesgdef.NewDeveloperDataId(nil)
	ddi.DeveloperDataIndex = 0
	ddi.ApplicationId = appID

	fdRec := mesgdef.NewFieldDescription(nil)
	fdRec.DeveloperDataIndex = 0
	fdRec.FieldDefinitionNumber = 1
	fdRec.FieldName = []string{"recovery_time"}
	fdRec.Units = []string{"s"}
	fdRec.FitBaseTypeId = basetype.Uint32

	fdEpoc := mesgdef.NewFieldDescription(nil)
	fdEpoc.DeveloperDataIndex = 0
	fdEpoc.FieldDefinitionNumber = 4
	fdEpoc.FieldName = []string{"peak_epoc"}
	fdEpoc.Units = []string{"l/kg"}
	fdEpoc.FitBaseTypeId = basetype.Float32

	fdVO2 := mesgdef.NewFieldDescription(nil)
	fdVO2.DeveloperDataIndex = 0
	fdVO2.FieldDefinitionNumber = 9
	fdVO2.FieldName = []string{"estimated_vo2_max"}
	fdVO2.Units = []string{"ml/min/kg"}
	fdVO2.FitBaseTypeId = basetype.Float32

	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = base.Add(10 * time.Second)
	rec.HeartRate = 155

	sess := mesgdef.NewSession(nil)
	sess.Sport = typedef.SportRunning
	sess.StartTime = base
	sess.Timestamp = base.Add(time.Hour)
	sess.TotalElapsedTime = 3_600_000
	sess.TotalTimerTime = 3_600_000
	sess.SetDeveloperFields(
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 1, Value: proto.Uint32(basetype.Uint32Invalid)}, // invalid → skipped
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 4, Value: proto.Float32(120.6)},
		proto.DeveloperField{DeveloperDataIndex: 0, Num: 9, Value: proto.Float32(52.2)},
	)

	act := mesgdef.NewActivity(nil)
	act.Timestamp = base.Add(time.Hour)
	act.NumSessions = 1
	act.Type = typedef.ActivityManual

	var buf bytes.Buffer
	enc := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2))
	if err := enc.Encode(&proto.FIT{
		Messages: []proto.Message{
			fileID.ToMesg(nil),
			ddi.ToMesg(nil),
			fdRec.ToMesg(nil),
			fdEpoc.ToMesg(nil),
			fdVO2.ToMesg(nil),
			rec.ToMesg(nil),
			sess.ToMesg(nil),
			act.ToMesg(nil),
		},
	}); err != nil {
		t.Fatalf("encode Suunto float32 FIT: %v", err)
	}

	ad, err := ParseFIT(bytes.NewReader(buf.Bytes()), "suunto_float32.fit")
	if err != nil {
		t.Fatalf("ParseFIT failed: %v", err)
	}

	if ad.SuuntoVO2max == nil || math.Abs(*ad.SuuntoVO2max-52.2) > 1e-4 {
		t.Errorf("SuuntoVO2max = %v, want 52.2", ad.SuuntoVO2max)
	}
	if ad.SuuntoPeakEPOC == nil || math.Abs(*ad.SuuntoPeakEPOC-120.6) > 1e-4 {
		t.Errorf("SuuntoPeakEPOC = %v, want 120.6", ad.SuuntoPeakEPOC)
	}
	if ad.SuuntoRecoveryTimeH != nil {
		t.Errorf("SuuntoRecoveryTimeH = %v, want nil for invalid sentinel", *ad.SuuntoRecoveryTimeH)
	}
}
