package workshop

import (
	"fmt"
	"testing"
	"time"
)

// The window is centred on the exact projected day: 17 uses in 28 days
// leave 28 days for 17 more. One use on each of 17 days spreads it by
// ceil(sqrt(28) * 0.497 / 0.607) = 5 days.
func TestForecastExactDaysDespiteFractionalDailyRate(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	task := TaskStatus{ID: "wax", Target: Target{GearTarget, "ski"}, Conditions: []ConditionStatus{{Metric: Uses, Limit: 17, Remaining: 17, Complete: true}}}
	var rows []Assignment
	for i := range 17 {
		rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: "ski", StartedAt: now.AddDate(0, 0, -i-1).Add(time.Hour)})
	}
	uses, err := ResolveUsage(rows, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewUsageIndex(uses, time.UTC).Forecast(now, time.UTC, []TaskStatus{task}, []ActiveSpan{{GearID: "ski", Start: now.AddDate(0, 0, -28)}}, nil)
	if err != nil || got[0].DueWindow == nil || !got[0].DueAt.Equal(now.AddDate(0, 0, 23)) || !got[0].DueWindow.Through.Equal(now.AddDate(0, 0, 33)) {
		t.Fatalf("%+v %v", got, err)
	}
}
