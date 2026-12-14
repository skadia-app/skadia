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

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

//go:fix inline
func fptr(v float64) *float64 { return new(v) }

// TestFixDistanceResets_SingleLap — keine Änderung bei normalem Verlauf
func TestFixDistanceResets_SingleLap(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(0.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(200.0)},
		{Time: now.Add(2 * time.Second), DistanceM: new(500.0)},
		{Time: now.Add(3 * time.Second), DistanceM: new(800.0)},
	}
	got := activityutil.FixDistanceResets(points)
	want := []float64{0.0, 200.0, 500.0, 800.0}
	for i, w := range want {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil, want %f", i, w)
		}
		if *got[i].DistanceM != w {
			t.Errorf("point %d: got %f, want %f", i, *got[i].DistanceM, w)
		}
	}
}

// TestFixDistanceResets_TwoLapReset — zweite Runde setzt Distanz zurück auf 0
func TestFixDistanceResets_TwoLapReset(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(200.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(500.0)},
		// GOTOES Reset: dist springt auf nahe 0
		{Time: now.Add(2 * time.Second), DistanceM: new(0.12)},
		{Time: now.Add(3 * time.Second), DistanceM: new(300.0)},
		{Time: now.Add(4 * time.Second), DistanceM: new(700.0)},
	}
	got := activityutil.FixDistanceResets(points)
	// Nach Reset: offset=500, also: 0.12+500=500.12, 300+500=800, 700+500=1200
	want := []float64{200.0, 500.0, 500.12, 800.0, 1200.0}
	for i, w := range want {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil, want %f", i, w)
		}
		if math.Abs(*got[i].DistanceM-w) > 0.01 {
			t.Errorf("point %d: got %f, want %f", i, *got[i].DistanceM, w)
		}
	}
}

// TestFixDistanceResets_NilDistances — nil-Punkte (kein GPS/keine Distanz) bleiben nil.
// Design: prevDist wird über nil-Punkte hinweg beibehalten (keine Rücksetzung auf 0).
// Wenn nach einem nil-Punkt die Distanz wieder klein ist (0.5 < 200-100=100),
// gilt das als Reset — der Distanzzähler hat sich zurückgesetzt (GPS-Dropout + Reset).
// Das ist das korrekte Verhalten für GOTOES-merged FITs.
func TestFixDistanceResets_NilDistances(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(200.0)},
		{Time: now.Add(1 * time.Second), DistanceM: nil},
		{Time: now.Add(2 * time.Second), DistanceM: new(0.5)}, // Reset nach 200m
		{Time: now.Add(3 * time.Second), DistanceM: new(300.0)},
	}
	got := activityutil.FixDistanceResets(points)
	if got[1].DistanceM != nil {
		t.Error("point 1: DistanceM should remain nil")
	}
	if got[2].DistanceM == nil {
		t.Fatal("point 2: DistanceM is nil")
	}
	if math.Abs(*got[2].DistanceM-200.5) > 0.01 {
		t.Errorf("point 2: got %f, want 200.5", *got[2].DistanceM)
	}
}

// TestFixDistanceResets_SmallDrop — kleiner Rückwärtssprung (<100m) ist kein Reset
// The threshold is 100m: drops smaller than 100m are NOT treated as resets.
func TestFixDistanceResets_SmallDrop(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		{Time: now, DistanceM: new(500.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(498.0)}, // 2m zurück, kein Reset
		{Time: now.Add(2 * time.Second), DistanceM: new(600.0)},
	}
	got := activityutil.FixDistanceResets(points)
	// Kein Offset — 498 < 500 aber < 100m Differenz
	if math.Abs(*got[1].DistanceM-498.0) > 0.01 {
		t.Errorf("point 1: got %f, want 498.0 (small drop should not trigger reset)", *got[1].DistanceM)
	}
	if math.Abs(*got[2].DistanceM-600.0) > 0.01 {
		t.Errorf("point 2: got %f, want 600.0", *got[2].DistanceM)
	}
}

// TestFixDistanceResets_ThreeSegments — drei gemergde Segmente (dreifacher Reset).
// Prüft, dass offset korrekt als Summe der Raw-Maxima akkumuliert wird:
// prevDist verfolgt den Raw-Wert (nicht den akkumulierten), damit offset beim
// zweiten Reset nur den Raw-Peak des zweiten Segments addiert (nicht den
// bereits akkumulierten Wert). Ergebnis: 500+400+300 = 1200m Total.
func TestFixDistanceResets_ThreeSegments(t *testing.T) {
	now := time.Now()
	points := []model.StreamPoint{
		// Segment 1: raw 0→500
		{Time: now, DistanceM: new(0.0)},
		{Time: now.Add(1 * time.Second), DistanceM: new(500.0)},
		// Reset 1: raw → 0.1 (offset becomes 500)
		{Time: now.Add(2 * time.Second), DistanceM: new(0.1)},
		{Time: now.Add(3 * time.Second), DistanceM: new(400.0)},
		// Reset 2: raw → 0.2 (offset becomes 500+400=900)
		{Time: now.Add(4 * time.Second), DistanceM: new(0.2)},
		{Time: now.Add(5 * time.Second), DistanceM: new(300.0)},
	}
	got := activityutil.FixDistanceResets(points)
	// Segment 1: 0→500 (no offset)
	// After Reset 1: 0.1+500=500.1, 400+500=900
	// After Reset 2: 0.2+900=900.2, 300+900=1200
	want := []float64{0.0, 500.0, 500.1, 900.0, 900.2, 1200.0}
	for i, w := range want {
		if got[i].DistanceM == nil {
			t.Fatalf("point %d: DistanceM is nil, want %f", i, w)
		}
		if math.Abs(*got[i].DistanceM-w) > 0.01 {
			t.Errorf("point %d: got %f, want %f", i, *got[i].DistanceM, w)
		}
	}
}

// TestExtractStreams_BatterySocScale tests BatterySoc Scale: /2
func TestExtractStreams_BatterySocScale(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	records := []*mesgdef.Record{
		{
			Timestamp:  now,
			BatterySoc: 200, // /2 = 100.0%
			// Set other fields to invalid to avoid noise
			PositionLat:  invalidSint32,
			PositionLong: invalidSint32,
		},
	}

	result := ExtractStreams(records, nil)
	if len(result) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(result))
	}

	if result[0].BatterySocPct == nil {
		t.Fatal("BatterySocPct: expected non-nil")
	}
	if math.Abs(*result[0].BatterySocPct-100.0) > 0.01 {
		t.Errorf("BatterySocPct: got %f, want 100.0", *result[0].BatterySocPct)
	}
}

func TestExtractStreams_HealthFieldsDoNotMapRawRespirationSeconds(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	records := []*mesgdef.Record{
		{
			Timestamp:               now,
			RespirationRate:         4,    // seconds per breath in FIT record fields
			EnhancedRespirationRate: 1850, // /100 = 18.5 breaths/min
			CurrentStress:           4210, // /100 = 42.1
			PositionLat:             invalidSint32,
			PositionLong:            invalidSint32,
		},
	}

	result := ExtractStreams(records, nil)
	if len(result) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(result))
	}
	if result[0].RespirationRate != nil {
		t.Fatalf("RespirationRate: got %v, want nil because FIT record respiration_rate is seconds per breath", *result[0].RespirationRate)
	}
	if result[0].EnhancedRespirationRate == nil {
		t.Fatal("EnhancedRespirationRate: expected non-nil")
	}
	if math.Abs(*result[0].EnhancedRespirationRate-18.5) > 0.001 {
		t.Errorf("EnhancedRespirationRate: got %f, want 18.5", *result[0].EnhancedRespirationRate)
	}
	if result[0].CurrentStress == nil {
		t.Fatal("CurrentStress: expected non-nil")
	}
	if math.Abs(*result[0].CurrentStress-42.1) > 0.001 {
		t.Errorf("CurrentStress: got %f, want 42.1", *result[0].CurrentStress)
	}
}

// TestExtractStreams_Po2Scale tests Po2 Scale: /100
func TestExtractStreams_Po2Scale(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	records := []*mesgdef.Record{
		{
			Timestamp:    now,
			Po2:          21, // /100 = 0.21
			PositionLat:  invalidSint32,
			PositionLong: invalidSint32,
		},
	}

	result := ExtractStreams(records, nil)
	if len(result) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(result))
	}

	if result[0].Po2 == nil {
		t.Fatal("Po2: expected non-nil")
	}
	if math.Abs(*result[0].Po2-0.21) > 0.001 {
		t.Errorf("Po2: got %f, want 0.21", *result[0].Po2)
	}
}

// TestExtractStreams_LeftPowerPhase tests Power Phase: raw / 0.7111111 = degrees
func TestExtractStreams_LeftPowerPhase(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	records := []*mesgdef.Record{
		{
			Timestamp:      now,
			LeftPowerPhase: []uint8{0, 128}, // [0/0.7111111, 128/0.7111111] = [0.0, ~180.0]
			PositionLat:    invalidSint32,
			PositionLong:   invalidSint32,
		},
	}

	result := ExtractStreams(records, nil)
	if len(result) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(result))
	}

	if result[0].LeftPowerPhaseStartDeg == nil {
		t.Fatal("LeftPowerPhaseStartDeg: expected non-nil")
	}
	if math.Abs(*result[0].LeftPowerPhaseStartDeg-0.0) > 0.01 {
		t.Errorf("LeftPowerPhaseStartDeg: got %f, want 0.0", *result[0].LeftPowerPhaseStartDeg)
	}

	if result[0].LeftPowerPhaseEndDeg == nil {
		t.Fatal("LeftPowerPhaseEndDeg: expected non-nil")
	}
	// 128 / 0.7111111 = ~180.0
	if math.Abs(*result[0].LeftPowerPhaseEndDeg-180.0) > 0.1 {
		t.Errorf("LeftPowerPhaseEndDeg: got %f, want ~180.0", *result[0].LeftPowerPhaseEndDeg)
	}
}

// TestExtractStreams_CycleLength16Priority tests CycleLength16 > CycleLength
func TestExtractStreams_CycleLength16Priority(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	records := []*mesgdef.Record{
		{
			Timestamp:     now,
			CycleLength16: 250, // /100 = 2.5 m (preferred)
			CycleLength:   150, // /100 = 1.5 m (should be ignored)
			PositionLat:   invalidSint32,
			PositionLong:  invalidSint32,
		},
	}

	result := ExtractStreams(records, nil)
	if len(result) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(result))
	}

	if result[0].CycleLengthM == nil {
		t.Fatal("CycleLengthM: expected non-nil")
	}
	if math.Abs(*result[0].CycleLengthM-2.5) > 0.01 {
		t.Errorf("CycleLengthM: got %f, want 2.5 (CycleLength16 preferred)", *result[0].CycleLengthM)
	}
}

// TestExtractStreams_CycleLengthFallback tests fallback to CycleLength when CycleLength16 is invalid
func TestExtractStreams_CycleLengthFallback(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	records := []*mesgdef.Record{
		{
			Timestamp:     now,
			CycleLength16: basetype.Uint16Invalid, // invalid → fallback
			CycleLength:   150,                    // /100 = 1.5 m
			PositionLat:   invalidSint32,
			PositionLong:  invalidSint32,
		},
	}

	result := ExtractStreams(records, nil)
	if len(result) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(result))
	}

	if result[0].CycleLengthM == nil {
		t.Fatal("CycleLengthM: expected non-nil")
	}
	if math.Abs(*result[0].CycleLengthM-1.5) > 0.01 {
		t.Errorf("CycleLengthM: got %f, want 1.5 (CycleLength fallback)", *result[0].CycleLengthM)
	}
}

// TestDeriveGPSMetrics_SampleTownScenario — 82 points, 0 with distance,
// 3 clusters separated by multi-hour gaps. Should derive distance for all GPS points.
func TestDeriveGPSMetrics_SampleTownScenario(t *testing.T) {
	base := time.Date(2014, 6, 21, 14, 19, 22, 0, time.UTC)
	lat, lng := 48.35, 10.90

	// Simulate 3 clusters: 30min, 10h gap, 15min, 5h gap, 37min
	var points []model.StreamPoint
	// Cluster 1: 30 points over 30min
	for i := range 30 {
		points = append(points, model.StreamPoint{
			Time: base.Add(time.Duration(i) * time.Minute),
			Lat:  new(lat + float64(i)*0.001),
			Lng:  new(lng),
		})
	}
	// 10.4h gap
	gap1 := base.Add(10*time.Hour + 24*time.Minute)
	for i := range 15 {
		points = append(points, model.StreamPoint{
			Time: gap1.Add(time.Duration(i) * time.Minute),
			Lat:  new(lat + 0.03 + float64(i)*0.001),
			Lng:  new(lng + 0.01),
		})
	}
	// 5.1h gap
	gap2 := gap1.Add(5*time.Hour + 6*time.Minute)
	for i := range 37 {
		points = append(points, model.StreamPoint{
			Time: gap2.Add(time.Duration(i) * time.Minute),
			Lat:  new(lat + 0.05 + float64(i)*0.001),
			Lng:  new(lng + 0.02),
		})
	}

	got := activityutil.FillMissingDistanceAndSpeed(activityutil.FixDistanceResets(points))

	// Every GPS point should now have distance
	nullCount := 0
	for _, p := range got {
		if p.Lat != nil && p.DistanceM == nil {
			nullCount++
		}
	}
	if nullCount > 0 {
		t.Errorf("%d GPS points still have nil distance", nullCount)
	}

	// Distance should be monotonically increasing
	var prev float64
	for i, p := range got {
		if p.DistanceM == nil {
			continue
		}
		if *p.DistanceM < prev {
			t.Errorf("point %d: distance decreased from %f to %f", i, prev, *p.DistanceM)
		}
		prev = *p.DistanceM
	}

	// Total distance should be reasonable (not 0, not millions)
	if prev < 1000 || prev > 100000 {
		t.Errorf("total distance %f seems unreasonable", prev)
	}
}

func TestExtractStreams_DeveloperFieldClearTextKeys(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	fieldDescs := []*mesgdef.FieldDescription{
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 8,
			FieldName:             []string{"Form Power"},
			Units:                 []string{"Watts"},
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 9,
			FieldName:             []string{"Leg Spring Stiffness"},
			Units:                 []string{"kN/m"},
		},
	}

	records := []*mesgdef.Record{
		{
			Timestamp: now,
			DeveloperFields: []proto.DeveloperField{
				{DeveloperDataIndex: 0, Num: 8, Value: proto.Float64(42.5)},
				{DeveloperDataIndex: 0, Num: 9, Value: proto.Float64(9.8)},
			},
		},
	}

	streams := ExtractStreams(records, fieldDescs)
	if len(streams) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(streams))
	}

	df := streams[0].DeveloperFields
	if df == nil {
		t.Fatal("expected developer fields, got nil")
	}

	if _, ok := df["Form Power"]; !ok {
		t.Errorf("expected key 'Form Power', got keys: %v", df)
	}
	if _, ok := df["Leg Spring Stiffness"]; !ok {
		t.Errorf("expected key 'Leg Spring Stiffness', got keys: %v", df)
	}
	if _, ok := df["8"]; ok {
		t.Error("numeric key '8' should not exist when clear-text name available")
	}
}

func TestExtractStreams_DeveloperFieldFallbackNumeric(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	records := []*mesgdef.Record{
		{
			Timestamp: now,
			DeveloperFields: []proto.DeveloperField{
				{DeveloperDataIndex: 0, Num: 5, Value: proto.Float64(1.23)},
			},
		},
	}

	streams := ExtractStreams(records, nil)
	if len(streams) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(streams))
	}

	df := streams[0].DeveloperFields
	if _, ok := df["5"]; !ok {
		t.Errorf("expected numeric fallback key '5', got keys: %v", df)
	}
}

func TestExtractStreams_DeveloperFieldScaleOffset(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	fieldDescs := []*mesgdef.FieldDescription{
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 1,
			FieldName:             []string{"skin_temperature"},
			Units:                 []string{"C"},
			FitBaseTypeId:         basetype.Uint16,
			Scale:                 100,
			Offset:                basetype.Sint8Invalid,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 2,
			FieldName:             []string{"heat_strain_index"},
			Units:                 []string{"a.u."},
			FitBaseTypeId:         basetype.Uint8,
			Scale:                 10,
			Offset:                basetype.Sint8Invalid,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 3,
			FieldName:             []string{"shifted_temp"},
			FitBaseTypeId:         basetype.Uint16,
			Scale:                 2,
			Offset:                10,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 4,
			FieldName:             []string{"invalid_sentinel"},
			FitBaseTypeId:         basetype.Uint16,
			Scale:                 100,
			Offset:                basetype.Sint8Invalid,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 5,
			FieldName:             []string{"float_with_scale"},
			FitBaseTypeId:         basetype.Float32,
			Scale:                 10,
			Offset:                basetype.Sint8Invalid,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 6,
			FieldName:             []string{"unscaled_int"},
			FitBaseTypeId:         basetype.Uint16,
			Scale:                 basetype.Uint8Invalid,
			Offset:                basetype.Sint8Invalid,
		},
	}

	records := []*mesgdef.Record{
		{
			Timestamp: now,
			DeveloperFields: []proto.DeveloperField{
				{DeveloperDataIndex: 0, Num: 1, Value: proto.Uint16(3302)},
				{DeveloperDataIndex: 0, Num: 2, Value: proto.Uint8(14)},
				{DeveloperDataIndex: 0, Num: 3, Value: proto.Uint16(50)},
				{DeveloperDataIndex: 0, Num: 4, Value: proto.Uint16(basetype.Uint16Invalid)},
				{DeveloperDataIndex: 0, Num: 5, Value: proto.Float32(37.5)},
				{DeveloperDataIndex: 0, Num: 6, Value: proto.Uint16(250)},
			},
		},
	}

	streams := ExtractStreams(records, fieldDescs)
	if len(streams) != 1 {
		t.Fatalf("expected 1 stream point, got %d", len(streams))
	}
	df := streams[0].DeveloperFields

	if got, ok := df["skin_temperature"].(float64); !ok || math.Abs(got-33.02) > 1e-9 {
		t.Errorf("skin_temperature = %#v, want 33.02", df["skin_temperature"])
	}
	if got, ok := df["heat_strain_index"].(float64); !ok || math.Abs(got-1.4) > 1e-9 {
		t.Errorf("heat_strain_index = %#v, want 1.4", df["heat_strain_index"])
	}
	if got, ok := df["shifted_temp"].(float64); !ok || math.Abs(got-15.0) > 1e-9 {
		t.Errorf("shifted_temp = %#v, want 15.0", df["shifted_temp"])
	}
	if _, exists := df["invalid_sentinel"]; exists {
		t.Errorf("invalid_sentinel should be skipped, got %#v", df["invalid_sentinel"])
	}
	if got, ok := df["float_with_scale"].(float32); !ok || got != 37.5 {
		t.Errorf("float_with_scale = %#v, want float32(37.5)", df["float_with_scale"])
	}
	if got, ok := df["unscaled_int"].(uint16); !ok || got != 250 {
		t.Errorf("unscaled_int = %#v, want uint16(250)", df["unscaled_int"])
	}
}

func TestParseMultiSessionFIT_PreservesDeveloperFields(t *testing.T) {
	base := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	strydAppID := []byte{0x18, 0xfb, 0x2c, 0xf0, 0x1a, 0x4b, 0x43, 0x0d, 0xad, 0x66, 0x98, 0x8c, 0x84, 0x74, 0x21, 0xf4}

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerGarmin
	fileID.TimeCreated = base

	ddi := mesgdef.NewDeveloperDataId(nil)
	ddi.DeveloperDataIndex = 0
	ddi.ApplicationId = strydAppID

	fdPower := mesgdef.NewFieldDescription(nil)
	fdPower.DeveloperDataIndex = 0
	fdPower.FieldDefinitionNumber = 0
	fdPower.FieldName = []string{"Power"}
	fdPower.Units = []string{"Watts"}
	fdPower.FitBaseTypeId = basetype.Uint16

	fdSkin := mesgdef.NewFieldDescription(nil)
	fdSkin.DeveloperDataIndex = 0
	fdSkin.FieldDefinitionNumber = 1
	fdSkin.FieldName = []string{"skin_temperature"}
	fdSkin.Units = []string{"C"}
	fdSkin.FitBaseTypeId = basetype.Uint16
	fdSkin.Scale = 100

	// Session 1 (cycling): base .. base+60s
	bikeRec := mesgdef.NewRecord(nil)
	bikeRec.Timestamp = base.Add(10 * time.Second)
	bikeRec.HeartRate = 140
	bikeRec.SetDeveloperFields(proto.DeveloperField{
		DeveloperDataIndex: 0,
		Num:                1,
		Value:              proto.Uint16(3325),
	})

	bikeSess := mesgdef.NewSession(nil)
	bikeSess.Sport = typedef.SportCycling
	bikeSess.StartTime = base
	bikeSess.Timestamp = base.Add(60 * time.Second)
	bikeSess.TotalElapsedTime = 60_000
	bikeSess.TotalTimerTime = 60_000

	// Session 2 (running): base+120s .. base+180s
	runStart := base.Add(120 * time.Second)
	runRec := mesgdef.NewRecord(nil)
	runRec.Timestamp = runStart.Add(10 * time.Second)
	runRec.HeartRate = 160
	runRec.SetDeveloperFields(proto.DeveloperField{
		DeveloperDataIndex: 0,
		Num:                0,
		Value:              proto.Uint16(265),
	})

	runSess := mesgdef.NewSession(nil)
	runSess.Sport = typedef.SportRunning
	runSess.StartTime = runStart
	runSess.Timestamp = runStart.Add(60 * time.Second)
	runSess.TotalElapsedTime = 60_000
	runSess.TotalTimerTime = 60_000

	act := mesgdef.NewActivity(nil)
	act.Timestamp = runStart.Add(60 * time.Second)
	act.NumSessions = 2
	act.Type = typedef.ActivityAutoMultiSport

	var buf bytes.Buffer
	enc := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2))
	err := enc.Encode(&proto.FIT{
		Messages: []proto.Message{
			fileID.ToMesg(nil),
			ddi.ToMesg(nil),
			fdPower.ToMesg(nil),
			fdSkin.ToMesg(nil),
			bikeRec.ToMesg(nil),
			bikeSess.ToMesg(nil),
			runRec.ToMesg(nil),
			runSess.ToMesg(nil),
			act.ToMesg(nil),
		},
	})
	if err != nil {
		t.Fatalf("encode multisport FIT: %v", err)
	}

	sessions, err := ParseMultiSessionFIT(buf.Bytes(), "multisport_dev.fit")
	if err != nil {
		t.Fatalf("ParseMultiSessionFIT failed: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(sessions))
	}

	// Cycling session: scaled clear-text skin_temperature + defs + app.
	bike := sessions[0]
	if len(bike.DeveloperFieldDefs) != 2 {
		t.Errorf("bike DeveloperFieldDefs = %d, want 2", len(bike.DeveloperFieldDefs))
	}
	if len(bike.DeveloperApps) != 1 || bike.DeveloperApps[0].AppName != "Stryd" {
		t.Errorf("bike DeveloperApps = %#v, want [Stryd]", bike.DeveloperApps)
	}
	if len(bike.Streams) != 1 {
		t.Fatalf("bike Streams = %d, want 1", len(bike.Streams))
	}
	if got, ok := bike.Streams[0].DeveloperFields["skin_temperature"].(float64); !ok || math.Abs(got-33.25) > 1e-9 {
		t.Errorf("bike skin_temperature = %#v, want 33.25", bike.Streams[0].DeveloperFields)
	}
	if _, numericKey := bike.Streams[0].DeveloperFields["1"]; numericKey {
		t.Errorf("bike should not have numeric fallback key '1': %#v", bike.Streams[0].DeveloperFields)
	}

	// Running session: clear-text Power + defs + app.
	run := sessions[1]
	if len(run.DeveloperFieldDefs) != 2 {
		t.Errorf("run DeveloperFieldDefs = %d, want 2", len(run.DeveloperFieldDefs))
	}
	if len(run.DeveloperApps) != 1 || run.DeveloperApps[0].AppName != "Stryd" {
		t.Errorf("run DeveloperApps = %#v, want [Stryd]", run.DeveloperApps)
	}
	if len(run.Streams) != 1 {
		t.Fatalf("run Streams = %d, want 1", len(run.Streams))
	}
	if got, ok := run.Streams[0].DeveloperFields["Power"].(uint16); !ok || got != 265 {
		t.Errorf("run Power = %#v, want uint16(265)", run.Streams[0].DeveloperFields)
	}
	if _, numericKey := run.Streams[0].DeveloperFields["0"]; numericKey {
		t.Errorf("run should not have numeric fallback key '0': %#v", run.Streams[0].DeveloperFields)
	}
}

func TestExtractStreams_DeveloperFieldsFormat(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fieldDescs := []*mesgdef.FieldDescription{
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 1,
			FieldName:             []string{"synthetic_value"},
			FitBaseTypeId:         basetype.Uint16,
			Scale:                 10,
			Offset:                basetype.Sint8Invalid,
		},
		{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 2,
			FieldName:             []string{model.DeveloperFieldsFormatKey},
			FitBaseTypeId:         basetype.Uint8,
			Scale:                 basetype.Uint8Invalid,
			Offset:                basetype.Sint8Invalid,
		},
	}
	records := []*mesgdef.Record{
		{
			Timestamp: now,
			DeveloperFields: []proto.DeveloperField{
				{DeveloperDataIndex: 0, Num: 1, Value: proto.Uint16(125)},
				{DeveloperDataIndex: 0, Num: 2, Value: proto.Uint8(7)},
			},
		},
		{
			Timestamp: now.Add(time.Second),
			DeveloperFields: []proto.DeveloperField{
				{DeveloperDataIndex: 0, Num: 2, Value: proto.Uint8(7)},
			},
		},
		{Timestamp: now.Add(2 * time.Second)},
	}

	streams := ExtractStreams(records, fieldDescs)
	if len(streams) != 3 {
		t.Fatalf("expected 3 stream points, got %d", len(streams))
	}

	first := streams[0]
	if first.DeveloperFieldsFormat != model.DeveloperFieldsFormatScaled {
		t.Error("point with developer fields should be flagged as scaled")
	}
	if _, exists := first.DeveloperFields[model.DeveloperFieldsFormatKey]; exists {
		t.Errorf("reserved key must not be imported: %#v", first.DeveloperFields)
	}
	if got, ok := first.DeveloperFields["synthetic_value"].(float64); !ok || math.Abs(got-12.5) > 1e-9 {
		t.Errorf("synthetic_value = %#v, want 12.5", first.DeveloperFields["synthetic_value"])
	}

	for i, sp := range streams[1:] {
		if sp.DeveloperFields != nil || sp.DeveloperFieldsFormat != 0 {
			t.Errorf("point %d without importable developer fields: fields=%#v scaled=%v",
				i+1, sp.DeveloperFields, sp.DeveloperFieldsFormat)
		}
	}
}

func TestExtractStreams_RadarNearestRange(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	radarDesc := func(scale uint8, offset int8) []*mesgdef.FieldDescription {
		return []*mesgdef.FieldDescription{{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: 3,
			FieldName:             []string{"radar_ranges"},
			Units:                 []string{"m"},
			FitBaseTypeId:         basetype.Sint16,
			Scale:                 scale,
			Offset:                offset,
		}}
	}
	nearest := func(t *testing.T, descs []*mesgdef.FieldDescription, ranges []int16) *int16 {
		t.Helper()
		streams := ExtractStreams([]*mesgdef.Record{{
			Timestamp: now,
			DeveloperFields: []proto.DeveloperField{
				{DeveloperDataIndex: 0, Num: 3, Value: proto.SliceInt16(ranges)},
			},
		}}, descs)
		if len(streams) != 1 {
			t.Fatalf("expected 1 stream point, got %d", len(streams))
		}
		return streams[0].RadarNearestRangeM
	}
	const invalid = basetype.Sint16Invalid

	for _, tc := range []struct {
		name   string
		scale  uint8
		offset int8
		ranges []int16
		want   *int16
	}{
		{"unscaled skips empty slots and sentinels", basetype.Uint8Invalid, basetype.Sint8Invalid,
			[]int16{-1, invalid, 12, 30}, new(int16(12))},
		{"unscaled no target", basetype.Uint8Invalid, basetype.Sint8Invalid,
			[]int16{-1, -1, invalid}, nil},
		{"unscaled zero range is a target", basetype.Uint8Invalid, basetype.Sint8Invalid,
			[]int16{-1, 0, 5}, new(int16(0))},
		{"scaled skips empty slots and sentinels", 10, basetype.Sint8Invalid,
			[]int16{-1, invalid, 125, 300}, new(int16(13))},
		{"scaled no target", 10, basetype.Sint8Invalid,
			[]int16{-1, invalid}, nil},
		{"scaled with offset", 2, 5,
			[]int16{4, 40}, new(int16(15))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := nearest(t, radarDesc(tc.scale, tc.offset), tc.ranges)
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("RadarNearestRangeM = %d, want nil", *got)
			case tc.want != nil && got == nil:
				t.Errorf("RadarNearestRangeM = nil, want %d", *tc.want)
			case tc.want != nil && *got != *tc.want:
				t.Errorf("RadarNearestRangeM = %d, want %d", *got, *tc.want)
			}
		})
	}
}

//go:fix inline
func ptrInt16(v int16) *int16 { return new(v) }

func TestExtractStreams_PromotedDeveloperFields(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	desc := func(num uint8, name string, base basetype.BaseType, scale uint8) *mesgdef.FieldDescription {
		return &mesgdef.FieldDescription{
			DeveloperDataIndex:    0,
			FieldDefinitionNumber: num,
			FieldName:             []string{name},
			FitBaseTypeId:         base,
			Scale:                 scale,
			Offset:                basetype.Sint8Invalid,
		}
	}
	unscaled := basetype.Uint8Invalid
	extract := func(t *testing.T, descs []*mesgdef.FieldDescription, values []proto.Value) model.StreamPoint {
		t.Helper()
		fields := make([]proto.DeveloperField, len(descs))
		for i, d := range descs {
			fields[i] = proto.DeveloperField{DeveloperDataIndex: 0, Num: d.FieldDefinitionNumber, Value: values[i]}
		}
		streams := ExtractStreams([]*mesgdef.Record{{Timestamp: now, DeveloperFields: fields}}, descs)
		if len(streams) != 1 {
			t.Fatalf("expected 1 stream point, got %d", len(streams))
		}
		return streams[0]
	}
	wantF := func(t *testing.T, name string, got *float64, want float64) {
		t.Helper()
		if got == nil || math.Abs(*got-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	wantI := func(t *testing.T, name string, got *int16, want int16) {
		t.Helper()
		if got == nil || *got != want {
			t.Errorf("%s = %v, want %d", name, got, want)
		}
	}

	t.Run("unscaled integers", func(t *testing.T) {
		sp := extract(t, []*mesgdef.FieldDescription{
			desc(1, "running_smoothness", basetype.Uint8, unscaled),
			desc(2, "glucose", basetype.Uint16, unscaled),
			desc(3, "radar_current", basetype.Uint16, unscaled),
			desc(4, "radar_total", basetype.Uint16, unscaled),
		}, []proto.Value{proto.Uint8(87), proto.Uint16(105), proto.Uint16(3), proto.Uint16(17)})
		wantF(t, "RunningSmoothnessPct", sp.RunningSmoothnessPct, 87)
		wantF(t, "GlucoseMgDl", sp.GlucoseMgDl, 105)
		wantI(t, "RadarVehicleCount", sp.RadarVehicleCount, 3)
		wantI(t, "RadarTotalCount", sp.RadarTotalCount, 17)
	})

	t.Run("sentinels are not promoted", func(t *testing.T) {
		sp := extract(t, []*mesgdef.FieldDescription{
			desc(1, "running_smoothness", basetype.Uint8, unscaled),
			desc(2, "glucose", basetype.Uint16, unscaled),
			desc(3, "radar_current", basetype.Uint16, unscaled),
			desc(4, "radar_total", basetype.Uint16, unscaled),
		}, []proto.Value{
			proto.Uint8(basetype.Uint8Invalid), proto.Uint16(basetype.Uint16Invalid),
			proto.Uint16(basetype.Uint16Invalid), proto.Uint16(basetype.Uint16Invalid),
		})
		if sp.RunningSmoothnessPct != nil || sp.GlucoseMgDl != nil || sp.RadarVehicleCount != nil || sp.RadarTotalCount != nil {
			t.Errorf("sentinels promoted: smoothness=%v glucose=%v current=%v total=%v",
				sp.RunningSmoothnessPct, sp.GlucoseMgDl, sp.RadarVehicleCount, sp.RadarTotalCount)
		}
	})

	t.Run("scaled integers and floats", func(t *testing.T) {
		sp := extract(t, []*mesgdef.FieldDescription{
			desc(1, "running_smoothness", basetype.Float32, unscaled),
			desc(2, "glucose", basetype.Uint16, 10),
			desc(3, "radar_current", basetype.Uint16, 2),
			desc(4, "radar_total", basetype.Sint16, unscaled),
		}, []proto.Value{proto.Float32(87.5), proto.Uint16(1055), proto.Uint16(7), proto.Int16(42)})
		wantF(t, "RunningSmoothnessPct", sp.RunningSmoothnessPct, 87.5)
		wantF(t, "GlucoseMgDl", sp.GlucoseMgDl, 105.5)
		wantI(t, "RadarVehicleCount", sp.RadarVehicleCount, 4) // 3.5 rounds half away from zero
		wantI(t, "RadarTotalCount", sp.RadarTotalCount, 42)
	})
}
