package activityutil

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestConsolidateStreamsByTime_MixedGroupResults(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 123, time.UTC)
	t1 := t0.Add(time.Second).In(time.FixedZone("sample", 3600))
	t2 := t0.Add(2 * time.Second)
	first := model.StreamPoint{
		Time: t1, Lat: new(1.0), Lng: new(2.0), AltitudeM: new(1.0),
		Heading: new(float32(10)), HeartRate: new(int16(11)), Calories: new(int32(21)),
		DeveloperFields: map[string]any{"mode": "first", "first": []int16{7}},
	}
	second := model.StreamPoint{
		Time: t1.UTC(), Lat: new(3.0), Lng: new(4.0), AltitudeM: new(2.0),
		Heading: new(float32(20)), HeartRate: new(int16(12)), Calories: new(int32(22)),
		Cadence: new(int16(80)), PowerW: new(int16(200)),
		DeveloperFields: map[string]any{"mode": "second", "second": true}, DeveloperFieldsFormat: 1,
	}
	third := model.StreamPoint{
		Time: t1.UTC(), Lat: new(4.0), AltitudeM: new(0.0),
		Heading: new(float32(0)), HeartRate: new(int16(0)), Calories: new(int32(0)),
		DeveloperFields: map[string]any{"mode": nil},
	}
	single := model.StreamPoint{Time: t2, DeveloperFields: map[string]any{}}
	zero := model.StreamPoint{Time: t0, HeartRate: new(int16(0))}
	in := []model.StreamPoint{first, {Time: t0}, second, single, third, zero, zero}
	last := model.StreamPoint{
		Time: t1, Lat: new(3.0), Lng: new(4.0), AltitudeM: new(0.0),
		Heading: new(float32(0)), HeartRate: new(int16(0)), Calories: new(int32(0)),
		Cadence: new(int16(80)), PowerW: new(int16(200)),
		DeveloperFields: map[string]any{"mode": nil, "first": []int16{7}, "second": true},
	}
	most := second
	most.Time = t1

	for _, tc := range []struct {
		name   string
		policy ConflictPolicy
		points []model.StreamPoint
	}{
		{"skip", ConflictSkip, []model.StreamPoint{first, second, third, zero, single}},
		{"last", ConflictLastNonNil, []model.StreamPoint{last, zero, single}},
		{"most", ConflictMostComplete, []model.StreamPoint{most, zero, single}},
		{"unknown", ConflictPolicy(99), []model.StreamPoint{first, second, third, zero, single}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := ConsolidateResult{
				Points: tc.points,
				Report: ConsolidateReport{
					InputRows: 7, OutputRows: len(tc.points), ExactDuplicates: 1, LosslessMerged: 1,
					ConflictGroups: 1, ConflictRows: 3, ClockJumpsDetected: 3,
					Conflicts: []TimestampConflict{{Time: t1.UTC(), RowCount: 3, Columns: []string{
						"altitude_m", "calories", "developer_fields.mode", "developer_fields_format",
						"heading", "heart_rate", "lat", "lat_lng_partial", "lng",
					}}},
				},
			}
			got := ConsolidateStreamsByTime(in, tc.policy)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("result = %#v, want %#v", got, want)
			}
		})
	}
}

func TestConsolidateStreamsByTime_ScalarSelectionAndOwnership(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, field := range []string{"AltitudeM", "Heading", "HeartRate", "Calories"} {
		for _, policy := range []ConflictPolicy{ConflictSkip, ConflictLastNonNil, ConflictMostComplete} {
			t.Run(field+"/"+[]string{"skip", "last", "most"}[policy], func(t *testing.T) {
				// Leading/trailing nils must not erase a measured zero. Equal
				// samples still return an owned pointer, not an input pointer.
				rows := []model.StreamPoint{{Time: t0}, {Time: t0}, {Time: t0}, {Time: t0}}
				setReflectField(&rows[1], field, 0)
				setReflectField(&rows[2], field, 0)
				got := ConsolidateStreamsByTime(rows, policy)
				want := ConsolidateResult{
					Points: []model.StreamPoint{rows[1]},
					Report: ConsolidateReport{InputRows: 4, OutputRows: 1, ExactDuplicates: 2, LosslessMerged: 1},
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("result = %#v, want %#v", got, want)
				}
				dst := reflect.ValueOf(got.Points[0]).FieldByName(field)
				for _, i := range []int{1, 2} {
					if dst.Pointer() == reflect.ValueOf(rows[i]).FieldByName(field).Pointer() {
						t.Fatalf("%s aliases input row %d", field, i)
					}
				}
			})
		}
	}
}

func TestConsolidateStreamsByTime_EqualFloatRepresentations(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		a, b model.StreamPoint
	}{
		{"signed zero", model.StreamPoint{AltitudeM: new(math.Copysign(0, -1)), Heading: new(float32(math.Copysign(0, -1)))},
			model.StreamPoint{AltitudeM: new(0.0), Heading: new(float32(0))}},
		{"NaN payload", model.StreamPoint{AltitudeM: new(math.Float64frombits(0x7ff8000000000001)), Heading: new(math.Float32frombits(0x7fc00001))},
			model.StreamPoint{AltitudeM: new(math.Float64frombits(0x7ff8000000000002)), Heading: new(math.Float32frombits(0x7fc00002))}},
		{"infinity", model.StreamPoint{AltitudeM: new(math.Inf(-1)), Heading: new(float32(math.Inf(1)))},
			model.StreamPoint{AltitudeM: new(math.Inf(-1)), Heading: new(float32(math.Inf(1)))}},
	} {
		for _, policy := range []ConflictPolicy{ConflictSkip, ConflictLastNonNil, ConflictMostComplete} {
			t.Run(tc.name+"/"+[]string{"skip", "last", "most"}[policy], func(t *testing.T) {
				a, b := tc.a, tc.b
				a.Time, b.Time = t0, t0
				got := ConsolidateStreamsByTime([]model.StreamPoint{a, b}, policy)
				if len(got.Points) != 1 || got.Report.ExactDuplicates != 1 || got.Report.ConflictGroups != 0 {
					t.Fatalf("equal floats must collapse without conflict: %+v", got.Report)
				}
				p := got.Points[0]
				// Equality does not replace the first representation, including
				// for LastNonNil: only genuinely different values replace it.
				if p.AltitudeM == nil || math.Float64bits(*p.AltitudeM) != math.Float64bits(*a.AltitudeM) ||
					p.Heading == nil || math.Float32bits(*p.Heading) != math.Float32bits(*a.Heading) {
					t.Fatal("equal later value replaced the first float representation")
				}
			})
		}
	}
}

func BenchmarkMergeGroupScalarConflicts(b *testing.B) {
	rows := make([]model.StreamPoint, 64)
	for i := range rows {
		rows[i] = model.StreamPoint{
			AltitudeM: new(float64(i)), Heading: new(float32(i)),
			HeartRate: new(int16(i)), Calories: new(int32(i)),
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		mergeGroup(rows, ConflictLastNonNil)
	}
}
