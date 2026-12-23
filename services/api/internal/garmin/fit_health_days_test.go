package garmin

import (
	"slices"
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

func syntheticOffset(at time.Time, offset time.Duration) proto.Message {
	c := mesgdef.NewTimestampCorrelation(nil)
	c.Timestamp, c.LocalTimestamp = at, at.Add(offset)
	return c.ToMesg(nil)
}

// Weight and oxygen readings carry the offset of their file, so their day does
// not depend on the zone of the account.
func TestWeightAndSpO2KeepDeviceOffset(t *testing.T) {
	at := time.Date(2026, 6, 15, 22, 30, 0, 0, time.UTC)
	weight := mesgdef.NewWeightScale(nil)
	weight.Timestamp, weight.Weight = at, 7200
	oxygen := mesgdef.NewSpo2Data(nil)
	oxygen.Timestamp, oxygen.ReadingSpo2, oxygen.ReadingConfidence = at, 96, 80
	array := mesgdef.NewHsaSpo2Data(nil)
	array.Timestamp, array.ReadingSpo2 = at.Add(time.Hour), []uint8{95, 0, 240, 94}
	messages := []proto.Message{syntheticFileID(typedef.File(30), at), weight.ToMesg(nil), oxygen.ToMesg(nil), array.ToMesg(nil)}
	for name, tc := range map[string]struct {
		extra []proto.Message
		want  *int
	}{
		"offset in the file": {[]proto.Message{syntheticOffset(at, 9*time.Hour)}, new(9 * 3600)},
		"no offset":          {nil, nil},
	} {
		raw, err := encodeSyntheticFIT(append(slices.Clip(messages), tc.extra...))
		if err != nil {
			t.Fatal(err)
		}
		weights, err := decodeWeight(raw, "user-1")
		if err != nil || len(weights.Entries) != 1 {
			t.Fatalf("%s: weight %+v %v", name, weights, err)
		}
		spo2, err := decodeSpO2(raw, "user-1")
		// Slots of an array without an interval are a minute apart.
		if err != nil || len(spo2.Snapshots) != 3 || !spo2.Snapshots[2].MeasuredAtUTC.Equal(at.Add(63*time.Minute)) {
			t.Fatalf("%s: oxygen %+v %v", name, spo2, err)
		}
		got := []*int{weights.Entries[0].Origin.FITOffsetSeconds}
		for _, s := range spo2.Snapshots {
			got = append(got, s.Origin.FITOffsetSeconds)
		}
		for i, offset := range got {
			if (offset == nil) != (tc.want == nil) || offset != nil && *offset != *tc.want {
				t.Errorf("%s: offset of value %d is %v, want %v", name, i, offset, tc.want)
			}
		}
	}
}

// Readiness belongs to the local day of the device, like the readiness of the
// platform export.
func TestMetricsFIT_ReadinessDay(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 6, 14, 22, 30, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		extra []proto.Message
		want  string
	}{
		"account zone":       {nil, "2026-06-15"},
		"offset in the file": {[]proto.Message{syntheticOffset(at, -4*time.Hour)}, "2026-06-14"},
	} {
		raw, err := encodeSyntheticFIT(append([]proto.Message{
			syntheticFileID(typedef.File(44), at),
			syntheticMessage(369,
				syntheticField(253, basetype.Uint32, proto.Uint32(datetime.ToUint32(at))),
				syntheticField(0, basetype.Sint16, proto.Int16(72))),
		}, tc.extra...))
		if err != nil {
			t.Fatal(err)
		}
		got := parseMetricsFIT(raw, "user-1", berlin)
		if got == nil || len(got.TrainingReadiness) != 1 || got.TrainingReadiness[0].CalendarDate != tc.want {
			t.Errorf("%s: %+v, want %s", name, got, tc.want)
		}
	}
}
