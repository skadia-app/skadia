package activityutil

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

//go:fix inline
func ptrF64(v float64) *float64 { return new(v) }

//go:fix inline
func ptrF32(v float32) *float32 { return new(v) }

//go:fix inline
func ptrI16(v int16) *int16 { return new(v) }

//go:fix inline
func ptrI32(v int32) *int32 { return new(v) }

func TestConsolidateStreamsByTime_ExactDuplicates(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Second)

	in := []model.StreamPoint{
		{Time: t0, Lat: new(47.1), Lng: new(11.2), HeartRate: new(int16(145))},
		{Time: t0, Lat: new(47.1), Lng: new(11.2), HeartRate: new(int16(145))},
		{Time: t0, Lat: new(47.1), Lng: new(11.2), HeartRate: new(int16(145))},
		{Time: t1, Lat: new(47.2), Lng: new(11.3), HeartRate: new(int16(150))},
	}

	res := ConsolidateStreamsByTime(in, ConflictSkip)
	if res.Report.InputRows != 4 || res.Report.OutputRows != 2 {
		t.Fatalf("rows = %d -> %d, want 4 -> 2", res.Report.InputRows, res.Report.OutputRows)
	}
	if res.Report.ExactDuplicates != 2 || res.Report.LosslessMerged != 0 {
		t.Fatalf("exact=%d lossless=%d, want 2, 0", res.Report.ExactDuplicates, res.Report.LosslessMerged)
	}
	if res.Report.ConflictGroups != 0 || len(res.Report.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", res.Report.Conflicts)
	}
	if len(res.Points) != 2 || *res.Points[0].HeartRate != 145 || *res.Points[1].HeartRate != 150 {
		t.Fatalf("unexpected points: %+v", res.Points)
	}
}

func TestConsolidateStreamsByTime_LosslessComplementarySplit(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	in := []model.StreamPoint{
		{Time: t0, Lat: new(47.1), Lng: new(11.2), AltitudeM: new(820.5)},
		{Time: t0, HeartRate: new(int16(162)), PowerW: new(int16(240))},
		{Time: t0, Cadence: new(int16(88)), DeveloperFields: map[string]any{"stamina_potential": 95}, DeveloperFieldsFormat: model.DeveloperFieldsFormatScaled},
	}

	res := ConsolidateStreamsByTime(in, ConflictSkip)
	if res.Report.OutputRows != 1 {
		t.Fatalf("output rows = %d, want 1", res.Report.OutputRows)
	}
	if res.Report.LosslessMerged != 2 || res.Report.ExactDuplicates != 0 {
		t.Fatalf("exact=%d lossless=%d, want 0, 2", res.Report.ExactDuplicates, res.Report.LosslessMerged)
	}
	if res.Report.ConflictGroups != 0 {
		t.Fatalf("unexpected conflicts: %+v", res.Report.Conflicts)
	}

	pt := res.Points[0]
	if pt.Lat == nil || *pt.Lat != 47.1 || pt.Lng == nil || *pt.Lng != 11.2 {
		t.Fatalf("lat/lng lost: %v, %v", pt.Lat, pt.Lng)
	}
	if pt.AltitudeM == nil || *pt.AltitudeM != 820.5 {
		t.Fatalf("altitude lost: %v", pt.AltitudeM)
	}
	if pt.HeartRate == nil || *pt.HeartRate != 162 || pt.PowerW == nil || *pt.PowerW != 240 || pt.Cadence == nil || *pt.Cadence != 88 {
		t.Fatalf("telemetry lost: hr=%v power=%v cad=%v", pt.HeartRate, pt.PowerW, pt.Cadence)
	}
	if pt.DeveloperFields["stamina_potential"] != 95 || pt.DeveloperFieldsFormat != model.DeveloperFieldsFormatScaled {
		t.Fatalf("developer fields lost: %+v (fmt=%d)", pt.DeveloperFields, pt.DeveloperFieldsFormat)
	}
}

func TestConsolidateStreamsByTime_PartialLatLngConflict(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	in := []model.StreamPoint{
		{Time: t0, Lat: new(47.1), Lng: nil, HeartRate: new(int16(140))},
		{Time: t0, Lat: new(47.1), Lng: new(11.2), HeartRate: new(int16(140))},
	}

	// Under ConflictSkip, partial Lat/Lng must be flagged and original rows preserved.
	skipRes := ConsolidateStreamsByTime(in, ConflictSkip)
	if skipRes.Report.ConflictGroups != 1 || skipRes.Report.ConflictRows != 2 {
		t.Fatalf("skip conflicts = %d groups / %d rows, want 1 / 2", skipRes.Report.ConflictGroups, skipRes.Report.ConflictRows)
	}
	if !slices.Contains(skipRes.Report.Conflicts[0].Columns, "lat_lng_partial") {
		t.Fatalf("expected lat_lng_partial in columns, got %v", skipRes.Report.Conflicts[0].Columns)
	}
	if len(skipRes.Points) != 2 {
		t.Fatalf("ConflictSkip must retain original rows verbatim, got %d", len(skipRes.Points))
	}

	// Under ConflictMostComplete, complete (Lat,Lng) scores 2 vs partial scoring 0.
	mcRes := ConsolidateStreamsByTime(in, ConflictMostComplete)
	if len(mcRes.Points) != 1 {
		t.Fatalf("most_complete len = %d, want 1", len(mcRes.Points))
	}
	if mcRes.Points[0].Lat == nil || mcRes.Points[0].Lng == nil || *mcRes.Points[0].Lng != 11.2 {
		t.Fatalf("most_complete picked partial row instead of complete row: %+v", mcRes.Points[0])
	}
}

func TestConsolidateStreamsByTime_ConflictPoliciesAndDeterministicTieBreak(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rowA := model.StreamPoint{Time: t0, HeartRate: new(int16(140)), PowerW: new(int16(200))}
	rowB := model.StreamPoint{Time: t0, HeartRate: new(int16(155)), PowerW: new(int16(250))}
	rowC := model.StreamPoint{Time: t0, HeartRate: new(int16(160)), PowerW: new(int16(210))}

	// 1. ConflictSkip preserves all 3 rows verbatim and reports sorted columns.
	skipRes := ConsolidateStreamsByTime([]model.StreamPoint{rowA, rowB, rowC}, ConflictSkip)
	if len(skipRes.Points) != 3 {
		t.Fatalf("skip output = %d, want 3", len(skipRes.Points))
	}
	if !slices.Equal(skipRes.Report.Conflicts[0].Columns, []string{"heart_rate", "power_w"}) {
		t.Fatalf("conflict columns = %v, want [heart_rate power_w]", skipRes.Report.Conflicts[0].Columns)
	}

	// 2. ConflictLastNonNil picks last in input order.
	lastRes := ConsolidateStreamsByTime([]model.StreamPoint{rowA, rowB, rowC}, ConflictLastNonNil)
	if len(lastRes.Points) != 1 || *lastRes.Points[0].HeartRate != 160 || *lastRes.Points[0].PowerW != 210 {
		t.Fatalf("last_non_nil got hr=%v pw=%v, want 160, 210", lastRes.Points[0].HeartRate, lastRes.Points[0].PowerW)
	}

	// 3. ConflictMostComplete tie-break MUST be identical across all 6 permutations.
	perms := [][]model.StreamPoint{
		{rowA, rowB, rowC},
		{rowA, rowC, rowB},
		{rowB, rowA, rowC},
		{rowB, rowC, rowA},
		{rowC, rowA, rowB},
		{rowC, rowB, rowA},
	}
	var expectedHR, expectedPW int16
	for idx, perm := range perms {
		mcRes := ConsolidateStreamsByTime(perm, ConflictMostComplete)
		if len(mcRes.Points) != 1 {
			t.Fatalf("perm %d: len=%d, want 1", idx, len(mcRes.Points))
		}
		if idx == 0 {
			expectedHR = *mcRes.Points[0].HeartRate
			expectedPW = *mcRes.Points[0].PowerW
		} else if *mcRes.Points[0].HeartRate != expectedHR || *mcRes.Points[0].PowerW != expectedPW {
			t.Fatalf("perm %d diverged: got (%d,%d), want (%d,%d)",
				idx, *mcRes.Points[0].HeartRate, *mcRes.Points[0].PowerW, expectedHR, expectedPW)
		}
	}
}

func TestConsolidateStreamsByTime_DeveloperFieldsMergeConflictAndNoAliasing(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	// Disjoint keys + numerically equivalent int vs float64 (JSONB round-trip) merge losslessly.
	map1 := map[string]any{
		"shared_num": 42,
		"only_a":     map[string]any{"nested": []any{1, 2}},
	}
	map2 := map[string]any{
		"shared_num": float64(42.0),
		"only_b":     "ok",
	}
	in := []model.StreamPoint{
		{Time: t0, DeveloperFields: map1, DeveloperFieldsFormat: model.DeveloperFieldsFormatScaled},
		{Time: t0, DeveloperFields: map2, DeveloperFieldsFormat: model.DeveloperFieldsFormatScaled},
	}
	res := ConsolidateStreamsByTime(in, ConflictSkip)
	if res.Report.ConflictGroups != 0 || len(res.Points) != 1 {
		t.Fatalf("expected lossless dev fields merge, got conflicts=%+v len=%d", res.Report.Conflicts, len(res.Points))
	}
	if res.Points[0].DeveloperFields["only_b"] != "ok" {
		t.Fatalf("missing merged key only_b: %+v", res.Points[0].DeveloperFields)
	}

	// Mutate output map & nested structures -> caller maps MUST NOT be modified!
	res.Points[0].DeveloperFields["mutated"] = true
	res.Points[0].DeveloperFields["only_a"].(map[string]any)["nested"].([]any)[0] = 999
	if _, leaked := map1["mutated"]; leaked {
		t.Fatal("copy-on-merge violated: output mutation leaked into caller map1")
	}
	if map1["only_a"].(map[string]any)["nested"].([]any)[0] != 1 {
		t.Fatal("deep copy-on-merge violated: nested mutation leaked into caller map1")
	}
	if _, leaked := map2["mutated"]; leaked {
		t.Fatal("copy-on-merge violated: output mutation leaked into caller map2")
	}

	// Conflicting key value + conflicting DeveloperFieldsFormat.
	conflictIn := []model.StreamPoint{
		{Time: t0, DeveloperFields: map[string]any{"power_iq": 200}, DeveloperFieldsFormat: 0},
		{Time: t0, DeveloperFields: map[string]any{"power_iq": 250}, DeveloperFieldsFormat: model.DeveloperFieldsFormatScaled},
	}
	conflictRes := ConsolidateStreamsByTime(conflictIn, ConflictSkip)
	if conflictRes.Report.ConflictGroups != 1 {
		t.Fatalf("expected conflict group, got %d", conflictRes.Report.ConflictGroups)
	}
	wantCols := []string{"developer_fields.power_iq", "developer_fields_format"}
	if !slices.Equal(conflictRes.Report.Conflicts[0].Columns, wantCols) {
		t.Fatalf("conflict columns = %v, want %v", conflictRes.Report.Conflicts[0].Columns, wantCols)
	}
}

func TestConsolidateParsedStreams_MonotonicRunsAndClockJumps(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	in := []model.StreamPoint{
		// Run 1: t+10 (dup), t+11
		{Time: t0.Add(10 * time.Second), Lat: new(47.1), Lng: new(11.1)},
		{Time: t0.Add(10 * time.Second), HeartRate: new(int16(130))},
		{Time: t0.Add(11 * time.Second), HeartRate: new(int16(132))},
		// Clock jump backward to t+5 (dup), then reaches t+10 again in Run 2
		{Time: t0.Add(5 * time.Second), HeartRate: new(int16(110))},
		{Time: t0.Add(5 * time.Second), HeartRate: new(int16(115))},
		{Time: t0.Add(10 * time.Second), Lat: new(48.0), Lng: new(12.0), HeartRate: new(int16(170))},
	}

	res := ConsolidateParsedStreams(in, ConflictLastNonNil)
	if res.Report.ClockJumpsDetected != 1 {
		t.Fatalf("ClockJumpsDetected = %d, want 1", res.Report.ClockJumpsDetected)
	}
	// Run 1 emits t+10 (merged) and t+11; Run 2 emits t+5 (last=115) and t+10 (separate from Run 1!).
	if len(res.Points) != 4 {
		t.Fatalf("output len = %d, want 4 (must not fuse across clock jump)", len(res.Points))
	}
	if *res.Points[0].HeartRate != 130 || *res.Points[0].Lat != 47.1 {
		t.Fatalf("run 1 t+10 corrupted: %+v", res.Points[0])
	}
	if *res.Points[2].HeartRate != 115 {
		t.Fatalf("run 2 t+5 expected ConflictLastNonNil=115, got %d", *res.Points[2].HeartRate)
	}
	if *res.Points[3].HeartRate != 170 || *res.Points[3].Lat != 48.0 {
		t.Fatalf("run 2 t+10 should stay separate from run 1: %+v", res.Points[3])
	}
	if res.Report.ClockJumpDuplicateTimestamps != 1 {
		t.Fatalf("ClockJumpDuplicateTimestamps = %d, want 1", res.Report.ClockJumpDuplicateTimestamps)
	}
}

func TestConsolidateStreamsByTime_MonotonicClockTypedSlicesNegZeroAndInf(t *testing.T) {
	// 1. Monotonic clock reading stripped: time.Now() vs time.Now().Round(0) must group identically.
	nowWithMono := time.Now()
	nowWithoutMono := nowWithMono.Round(0)
	monoRes := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: nowWithMono, HeartRate: new(int16(140))},
		{Time: nowWithoutMono, PowerW: new(int16(230))},
	}, ConflictSkip)
	if len(monoRes.Points) != 1 || *monoRes.Points[0].HeartRate != 140 || *monoRes.Points[0].PowerW != 230 {
		t.Fatalf("monotonic clock mismatch prevented grouping: %+v", monoRes)
	}

	// 2. Typed slices in DeveloperFields: copy-on-merge aliasing, typed vs []any JSONB equality, and canonical hash parity.
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	typedBytes := []uint8{10, 20, 30}
	typedF64 := []float64{1.5, 2.5}
	resSlices := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, DeveloperFields: map[string]any{"radar_ranges": typedBytes, "arr": typedF64}},
		{Time: t0, DeveloperFields: map[string]any{"radar_ranges": []any{float64(10), float64(20), float64(30)}, "arr": []any{1.5, 2.5}}},
	}, ConflictSkip)
	if resSlices.Report.ConflictGroups != 0 || len(resSlices.Points) != 1 {
		t.Fatalf("typed slice vs []any triggered spurious conflict: %+v", resSlices.Report)
	}
	// Mutate output slice -> caller typed slice MUST remain untouched.
	resSlices.Points[0].DeveloperFields["radar_ranges"].([]uint8)[0] = 99
	if typedBytes[0] != 10 {
		t.Fatal("typed slice aliasing violated: output mutation leaked into caller []uint8")
	}

	// Canonical hash of []uint8{10,20} must match []any{float64(10), float64(20)}.
	pBytes := model.StreamPoint{Time: t0, DeveloperFields: map[string]any{"k": []uint8{10, 20}}}
	pAny := model.StreamPoint{Time: t0, DeveloperFields: map[string]any{"k": []any{float64(10), float64(20)}}}
	if canonicalRowHash(&pBytes) != canonicalRowHash(&pAny) {
		t.Fatal("canonicalRowHash diverged between []uint8 and []any numeric slice")
	}

	// 3. -0.0 vs +0.0 is lossless and hashes identically.
	negZero := math.Copysign(0, -1)
	posZero := 0.0
	zeroRes := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, AltitudeM: new(negZero)},
		{Time: t0, AltitudeM: new(posZero)},
	}, ConflictSkip)
	if zeroRes.Report.ConflictGroups != 0 || len(zeroRes.Points) != 1 {
		t.Fatalf("-0.0 vs +0.0 should be lossless, got %+v", zeroRes.Report)
	}
	pNeg := model.StreamPoint{Time: t0, AltitudeM: new(negZero)}
	pPos := model.StreamPoint{Time: t0, AltitudeM: new(posZero)}
	if canonicalRowHash(&pNeg) != canonicalRowHash(&pPos) {
		t.Fatal("canonicalRowHash diverged between -0.0 and +0.0")
	}

	// 4. Identical NaN vs NaN deduplicates cleanly, NaN vs finite flags conflict,
	// and ±Inf does not count toward completenessScore or valid Lat/Lng.
	nanRes := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, AltitudeM: new(math.NaN())},
		{Time: t0, AltitudeM: new(math.NaN())},
	}, ConflictSkip)
	if nanRes.Report.ConflictGroups != 0 || nanRes.Report.ExactDuplicates != 1 {
		t.Fatalf("identical NaN vs NaN must deduplicate as exact duplicate, got %+v", nanRes.Report)
	}
	nanFiniteRes := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, AltitudeM: new(math.NaN())},
		{Time: t0, AltitudeM: new(123.0)},
	}, ConflictSkip)
	if nanFiniteRes.Report.ConflictGroups != 1 {
		t.Fatalf("NaN vs finite must flag conflict, got %+v", nanFiniteRes.Report)
	}
	pInf := model.StreamPoint{Time: t0, Lat: new(math.Inf(1)), Lng: new(11.0), AltitudeM: new(math.Inf(-1))}
	if completenessScore(&pInf) != 0 {
		t.Fatalf("±Inf fields must score 0, got %d", completenessScore(&pInf))
	}
	// Special float sentinel in DeveloperFields must NOT collide with literal string "NaN".
	pDevNaN := model.StreamPoint{Time: t0, DeveloperFields: map[string]any{"x": math.NaN()}}
	pDevStr := model.StreamPoint{Time: t0, DeveloperFields: map[string]any{"x": "NaN"}}
	if canonicalRowHash(&pDevNaN) == canonicalRowHash(&pDevStr) {
		t.Fatal("DeveloperFields NaN hash collided with string \"NaN\"")
	}
}

func TestConsolidateStreamsByTime_SubSecondPreservedAndNaNConflict(t *testing.T) {
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t02 := t0.Add(200 * time.Millisecond)
	t04 := t0.Add(400 * time.Millisecond)

	in := []model.StreamPoint{
		{Time: t0, HeartRate: new(int16(140))},
		{Time: t02, HeartRate: new(int16(141))},
		{Time: t02, PowerW: new(int16(220))},
		{Time: t04, HeartRate: new(int16(142))},
	}
	res := ConsolidateStreamsByTime(in, ConflictSkip)
	if len(res.Points) != 3 {
		t.Fatalf("sub-second timestamps collapsed: got %d, want 3", len(res.Points))
	}
	if !res.Points[1].Time.Equal(t02) || *res.Points[1].HeartRate != 141 || *res.Points[1].PowerW != 220 {
		t.Fatalf("sub-second lossless merge failed: %+v", res.Points[1])
	}

	nanIn := []model.StreamPoint{
		{Time: t0, AltitudeM: new(math.NaN())},
		{Time: t0, AltitudeM: new(500.0)},
	}
	nanRes := ConsolidateStreamsByTime(nanIn, ConflictSkip)
	if nanRes.Report.ConflictGroups != 1 || !slices.Contains(nanRes.Report.Conflicts[0].Columns, "altitude_m") {
		t.Fatalf("NaN vs finite should flag altitude_m conflict, got %+v", nanRes.Report.Conflicts)
	}
}

// TestConsolidateStreamsCoversAllStreamPointFields enforces via reflection that
// every exported field of model.StreamPoint is handled by consolidation,
// conflict detection, completeness scoring, and canonical hashing.
// If a new field is added to model.StreamPoint without updating
// stream_consolidate.go, this test fails immediately.
func TestConsolidateStreamsCoversAllStreamPointFields(t *testing.T) {
	covered := map[string]bool{
		"Time":                  true,
		"Lat":                   true,
		"Lng":                   true,
		"DeveloperFields":       true,
		"DeveloperFieldsFormat": true,
	}
	for _, fd := range streamF64Fields {
		if covered[fd.fieldName] {
			t.Fatalf("duplicate f64 descriptor: %s", fd.fieldName)
		}
		covered[fd.fieldName] = true
	}
	for _, fd := range streamF32Fields {
		if covered[fd.fieldName] {
			t.Fatalf("duplicate f32 descriptor: %s", fd.fieldName)
		}
		covered[fd.fieldName] = true
	}
	for _, fd := range streamI16Fields {
		if covered[fd.fieldName] {
			t.Fatalf("duplicate i16 descriptor: %s", fd.fieldName)
		}
		covered[fd.fieldName] = true
	}
	for _, fd := range streamI32Fields {
		if covered[fd.fieldName] {
			t.Fatalf("duplicate i32 descriptor: %s", fd.fieldName)
		}
		covered[fd.fieldName] = true
	}

	typ := reflect.TypeFor[model.StreamPoint]()
	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	for sf := range typ.Fields() {
		if !sf.IsExported() {
			continue
		}
		if !covered[sf.Name] {
			t.Fatalf("model.StreamPoint.%s is NOT handled by stream_consolidate.go; add it to the field descriptors", sf.Name)
		}
		if sf.Name == "Time" || sf.Name == "Lat" || sf.Name == "Lng" || sf.Name == "DeveloperFields" || sf.Name == "DeveloperFieldsFormat" {
			continue
		}

		// Dynamically verify lossless merge, conflict detection, and canonical hash differentiation.
		var empty, a, b model.StreamPoint
		empty.Time, a.Time, b.Time = t0, t0, t0
		setReflectField(&a, sf.Name, 11)
		setReflectField(&b, sf.Name, 22)

		// Lossless complement: empty + a -> 1 row with a's value.
		lossless := ConsolidateStreamsByTime([]model.StreamPoint{empty, a}, ConflictSkip)
		if lossless.Report.ConflictGroups != 0 || len(lossless.Points) != 1 {
			t.Fatalf("field %s: expected lossless merge, got %+v", sf.Name, lossless.Report)
		}
		if reflect.ValueOf(lossless.Points[0]).FieldByName(sf.Name).IsNil() {
			t.Fatalf("field %s: lossless merge dropped value", sf.Name)
		}

		// Conflict detection: a + b -> 1 conflict group with 1 column.
		conflict := ConsolidateStreamsByTime([]model.StreamPoint{a, b}, ConflictSkip)
		if conflict.Report.ConflictGroups != 1 || len(conflict.Report.Conflicts[0].Columns) != 1 {
			t.Fatalf("field %s: expected 1 conflict column, got %+v", sf.Name, conflict.Report.Conflicts)
		}

		// Completeness score & canonical hash: a and b both score 1 and hash differently.
		if completenessScore(&a) != 1 || completenessScore(&b) != 1 {
			t.Fatalf("field %s: expected completenessScore == 1, got %d / %d", sf.Name, completenessScore(&a), completenessScore(&b))
		}
		if canonicalRowHash(&a) == canonicalRowHash(&b) {
			t.Fatalf("field %s: canonicalRowHash failed to distinguish values", sf.Name)
		}
	}
}

func setReflectField(p *model.StreamPoint, fieldName string, val int) {
	fv := reflect.ValueOf(p).Elem().FieldByName(fieldName)
	switch fv.Type() {
	case reflect.TypeFor[*float64]():
		v := float64(val)
		fv.Set(reflect.ValueOf(&v))
	case reflect.TypeFor[*float32]():
		v := float32(val)
		fv.Set(reflect.ValueOf(&v))
	case reflect.TypeFor[*int16]():
		v := int16(val)
		fv.Set(reflect.ValueOf(&v))
	case reflect.TypeFor[*int32]():
		v := int32(val)
		fv.Set(reflect.ValueOf(&v))
	default:
		panic("unexpected field type for " + fieldName + ": " + fv.Type().String())
	}
}

func TestConsolidateMostCompletePreservesNonConflictingColumns(t *testing.T) {
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	lat, lng := 48.1351, 11.5820
	hrA, hrB := int16(140), int16(152)
	pwr := int16(260)
	cad := int16(88)

	rowA := model.StreamPoint{
		Time:            t0,
		Lat:             &lat,
		Lng:             &lng,
		HeartRate:       &hrA,
		DeveloperFields: map[string]any{"only_a": 1, "shared": "a"},
	}
	rowB := model.StreamPoint{
		Time:            t0,
		HeartRate:       &hrB,
		PowerW:          &pwr,
		Cadence:         &cad,
		DeveloperFields: map[string]any{"only_b": 2, "shared": "b"},
	}

	// Both rows score 4 (A: lat+lng=2, hr=1, dev=1; B: hr=1, pwr=1, cad=1, dev=1)
	// Give B one extra scalar field so B unambiguously wins the conflicting HR & shared dev key.
	alt := 520.0
	rowB.AltitudeM = &alt

	res := ConsolidateStreamsByTime([]model.StreamPoint{rowA, rowB}, ConflictMostComplete)
	if len(res.Points) != 1 {
		t.Fatalf("expected 1 point, got %d", len(res.Points))
	}
	got := res.Points[0]
	// Conflicting HR comes from winner B.
	if got.HeartRate == nil || *got.HeartRate != 152 {
		t.Fatalf("expected winner HR=152, got %v", got.HeartRate)
	}
	// Non-conflicting GPS from A MUST be preserved.
	if got.Lat == nil || got.Lng == nil || *got.Lat != lat || *got.Lng != lng {
		t.Fatalf("expected non-conflicting GPS from rowA preserved, got lat=%v lng=%v", got.Lat, got.Lng)
	}
	// Non-conflicting Power/Cadence/Altitude from B MUST be preserved.
	if got.PowerW == nil || *got.PowerW != 260 || got.Cadence == nil || *got.Cadence != 88 {
		t.Fatalf("expected power/cadence preserved, got pwr=%v cad=%v", got.PowerW, got.Cadence)
	}
	// DeveloperFields: non-conflicting keys from both A and B preserved; conflicting key from winner B.
	if got.DeveloperFields["only_a"] != 1 || got.DeveloperFields["only_b"] != 2 || got.DeveloperFields["shared"] != "b" {
		t.Fatalf("unexpected DeveloperFields: %#v", got.DeveloperFields)
	}
}

func TestCompletenessScoreCapsDeveloperFieldsWeight(t *testing.T) {
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	lat, lng := 48.1351, 11.5820
	hr := int16(145)
	pwr := int16(250)

	coreRow := model.StreamPoint{
		Time:      t0,
		Lat:       &lat,
		Lng:       &lng,
		HeartRate: &hr,
		PowerW:    &pwr,
	}
	devHeavyRow := model.StreamPoint{
		Time: t0,
		DeveloperFields: map[string]any{
			"k1": 1, "k2": 2, "k3": 3, "k4": 4, "k5": 5, "k6": 6,
		},
	}

	if completenessScore(&devHeavyRow) != 1 {
		t.Fatalf("expected devHeavyRow completenessScore == 1, got %d", completenessScore(&devHeavyRow))
	}
	if completenessScore(&coreRow) <= completenessScore(&devHeavyRow) {
		t.Fatalf("expected coreRow (%d) to outscore devHeavyRow (%d)",
			completenessScore(&coreRow), completenessScore(&devHeavyRow))
	}
}

func TestConsolidateIdenticalNaNAndLargeInt64DevFields(t *testing.T) {
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	nanA := math.NaN()
	nanB := math.NaN()

	// Two identical rows carrying NaN must deduplicate as exact duplicates, not conflict.
	resNaN := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, AltitudeM: &nanA},
		{Time: t0, AltitudeM: &nanB},
	}, ConflictSkip)
	if resNaN.Report.ConflictGroups != 0 || len(resNaN.Points) != 1 || resNaN.Report.ExactDuplicates != 1 {
		t.Fatalf("expected identical NaN rows to deduplicate losslessly, got %+v", resNaN.Report)
	}

	// Two int64 values > 2^53 that collide in float64 MUST be detected as a conflict.
	const bigA int64 = (1 << 53) + 1
	const bigB int64 = (1 << 53) + 2
	resInt := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, DeveloperFields: map[string]any{"id": bigA}},
		{Time: t0, DeveloperFields: map[string]any{"id": bigB}},
	}, ConflictSkip)
	if resInt.Report.ConflictGroups != 1 || len(resInt.Points) != 2 {
		t.Fatalf("expected distinct int64 > 2^53 to conflict, got %+v", resInt.Report)
	}

	// Equal int64 > 2^53 MUST deduplicate losslessly.
	resIntEq := ConsolidateStreamsByTime([]model.StreamPoint{
		{Time: t0, DeveloperFields: map[string]any{"id": bigA}},
		{Time: t0, DeveloperFields: map[string]any{"id": bigA}},
	}, ConflictSkip)
	if resIntEq.Report.ConflictGroups != 0 || len(resIntEq.Points) != 1 {
		t.Fatalf("expected equal int64 > 2^53 to deduplicate, got %+v", resIntEq.Report)
	}
}

func TestIsStrictlyMonotonicUnique(t *testing.T) {
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	if !IsStrictlyMonotonicUnique(nil) {
		t.Fatal("nil slice should be strictly monotonic unique")
	}
	if !IsStrictlyMonotonicUnique([]model.StreamPoint{{Time: t0}, {Time: t0.Add(time.Second)}}) {
		t.Fatal("strictly increasing timestamps should return true")
	}
	if IsStrictlyMonotonicUnique([]model.StreamPoint{{Time: t0}, {Time: t0}}) {
		t.Fatal("duplicate timestamp should return false")
	}
	if IsStrictlyMonotonicUnique([]model.StreamPoint{{Time: t0.Add(time.Second)}, {Time: t0}}) {
		t.Fatal("backward jump should return false")
	}
}
