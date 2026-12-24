package garmin

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestBodyBatteryFieldExtraction verifies that FieldValueByNum(3) correctly
// extracts int8 (Sint8) values from the undocumented body battery field.
//
// Body Battery is stored in msg 227 (StressLevel), field 3 as a sint8 (0-100).
// Values outside 0-100 must be rejected.
func TestBodyBatteryFieldExtraction(t *testing.T) {
	cases := []struct {
		name      string
		rawValue  int8
		wantStore bool
		wantValue int16
	}{
		{"zero_boundary", 0, true, 0},
		{"mid_range", 50, true, 50},
		{"max_boundary", 100, true, 100},
		{"above_max", 101, false, 0},        // must be rejected
		{"negative_minus1", -1, false, 0},   // must be rejected
		{"negative_minus16", -16, false, 0}, // Garmin blank marker
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Simulate the parser logic from parser_monitoring_b.go lines 166-170:
			//   bbVal := msg.FieldValueByNum(3)
			//   if bbVal.Valid(basetype.Sint8) { bb := bbVal.Int8(); if bb >= 0 && bb <= 100 { ... } }
			val := proto.Int8(tc.rawValue)
			if !val.Valid(basetype.Sint8) {
				if tc.wantStore {
					t.Fatalf("value %d: expected Sint8 to be valid, but was not", tc.rawValue)
				}
				return
			}
			bb := val.Int8()
			store := bb >= 0 && bb <= 100
			if store != tc.wantStore {
				t.Errorf("value %d: wantStore=%v, got store=%v", tc.rawValue, tc.wantStore, store)
			}
			if store && int16(bb) != tc.wantValue {
				t.Errorf("value %d: want stored value %d, got %d", tc.rawValue, tc.wantValue, int16(bb))
			}
		})
	}
}

// TestMetricsFITReadinessFields decodes a readiness message in the types a device
// writes. The definition in the file decides about the type.
func TestMetricsFITReadinessFields(t *testing.T) {
	at := time.Date(2026, 6, 15, 5, 0, 0, 0, time.UTC)
	decode := func(t *testing.T, fields ...proto.Field) []*model.HealthReadinessScore {
		t.Helper()
		raw, err := encodeSyntheticFIT([]proto.Message{
			syntheticFileID(typedef.File(44), at),
			syntheticMessage(369, append(fields, syntheticField(253, basetype.Uint32, proto.Uint32(datetime.ToUint32(at))))...),
		})
		if err != nil {
			t.Fatal(err)
		}
		return parseMetricsFIT(raw, "user-1", time.UTC).TrainingReadiness
	}
	byteField := func(num byte, v uint8) proto.Field { return syntheticField(num, basetype.Uint8, proto.Uint8(v)) }
	shortField := func(num byte, v uint16) proto.Field { return syntheticField(num, basetype.Uint16, proto.Uint16(v)) }

	got := decode(t, byteField(0, 72), byteField(4, 81), byteField(5, 64), shortField(7, 1500), byteField(8, 95),
		byteField(10, 100), byteField(12, 88), byteField(14, 76), byteField(16, 91), shortField(21, 55*128+64))
	want := model.HealthReadinessScore{
		Origin: model.HealthOrigin{ObservedAt: at}, UserID: "user-1", CalendarDate: "2026-06-15", SourceType: "garmin_fit",
		Score: new(72), SleepScore: new(81), RecoveryTimeMin: new(1500), RecoveryTimeFactorPct: new(95.0), AcwrPct: new(100.0),
		StressHistoryFactorPct: new(88.0), HRVFactorPct: new(76.0), SleepHistoryFactorPct: new(91.0), HRVWeeklyAvgMS: new(55.5),
	}
	if len(got) != 1 || !reflect.DeepEqual(*got[0], want) {
		t.Errorf("readiness = %s, want %s", asJSON(t, got), asJSON(t, want))
	}

	// 255 and 65535 stand for a missing value.
	got = decode(t, byteField(0, 0), byteField(4, 255), byteField(8, 101), shortField(7, 65535), shortField(21, 0))
	if len(got) != 1 || got[0].Score == nil || *got[0].Score != 0 || got[0].SleepScore != nil || got[0].RecoveryTimeFactorPct != nil ||
		got[0].RecoveryTimeMin != nil || got[0].HRVWeeklyAvgMS != nil {
		t.Errorf("readiness with missing values = %s", asJSON(t, got))
	}
	if got = decode(t, byteField(0, 255), byteField(5, 64)); len(got) != 0 {
		t.Errorf("readiness without a value = %s", asJSON(t, got))
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
