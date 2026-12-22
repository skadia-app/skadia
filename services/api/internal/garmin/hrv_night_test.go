package garmin

import (
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

// Message 281 describes heat and altitude acclimation.
func TestMetricsFIT_AcclimationIsNoHRV(t *testing.T) {
	at := time.Date(2026, 6, 15, 5, 0, 0, 0, time.UTC)
	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.File(44), at),
		syntheticMessage(281,
			syntheticField(253, basetype.Uint32, proto.Uint32(datetime.ToUint32(at))),
			syntheticField(0, basetype.Uint16, proto.Uint16(55*128))),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := parseMetricsFIT(raw, "user-1"); got == nil || len(got.HRVNightValues) != 0 || len(got.HRVSnapshots) != 0 {
		t.Errorf("acclimation read as HRV: %+v", got)
	}
}
