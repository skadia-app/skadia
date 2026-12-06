package activityutil

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCalcMovingTimeForTupleUsesSportThreshold(t *testing.T) {
	slow := 0.3
	streams := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &slow},
		{Time: time.Unix(10, 0), SpeedMS: &slow},
	}
	if got := CalcMovingTimeForTuple(streams, "walking", ""); got != 10 {
		t.Fatalf("walking moving time = %d, want 10", got)
	}
	if got := CalcMovingTimeForTuple(streams, "running", ""); got != 0 {
		t.Fatalf("running moving time = %d, want 0", got)
	}
}

func TestStreamMovingTimeUsesTupleAndFallback(t *testing.T) {
	slow := 0.3
	still := 0.0
	streams := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &slow},
		{Time: time.Unix(10, 0), SpeedMS: &slow},
		{Time: time.Unix(20, 0), SpeedMS: &still},
	}
	if got := StreamMovingTime(streams, "walking", "", 99); got != 10 {
		t.Fatalf("walking moving time = %d, want 10", got)
	}
	// No interval reaches the running threshold: fall back to the caller's value.
	if got := StreamMovingTime(streams, "running", "", 99); got != 99 {
		t.Fatalf("running moving time = %d, want fallback 99", got)
	}
}

// A standstill must not count as moving when the sport is unknown.
func TestCalcMovingTimeForTupleUnknownSportExcludesStandstill(t *testing.T) {
	moving := 3.0
	still := 0.0
	streams := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &moving},
		{Time: time.Unix(10, 0), SpeedMS: &moving},
		{Time: time.Unix(20, 0), SpeedMS: &still},
		{Time: time.Unix(30, 0), SpeedMS: &still},
	}
	if got := CalcMovingTimeForTuple(streams, "unknown", ""); got != 10 {
		t.Fatalf("unknown moving time = %d, want 10", got)
	}
}
