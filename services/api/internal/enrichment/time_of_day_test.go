package enrichment

import (
	"slices"
	"testing"
	"time"

	"github.com/sixdouglas/suncalc"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestTimeOfDayPeriodsMidnight(t *testing.T) {
	for _, tc := range []struct {
		lat   float64
		month time.Month
		want  string
	}{
		{52, time.June, "astronomische-daemmerung"},
		{60, time.June, "nautische-daemmerung"},
		{64, time.June, "buergerliche-daemmerung"},
		{52, time.December, "nacht"},
		{-52, time.December, "astronomische-daemmerung"},
	} {
		for _, hour := range []int{0, 23} {
			start := time.Date(2026, tc.month, 21, hour, 30, 0, 0, time.UTC)
			periods := TimeOfDayPeriods(tc.lat, 0, start, start.Add(time.Hour))
			if len(periods) == 0 || periods[0] != tc.want {
				t.Errorf("latitude %g at %s: got %v, want %s", tc.lat, start, periods, tc.want)
			}
		}
	}
}

func TestTimeOfDayPeriodsInstantAtDawn(t *testing.T) {
	date := time.Date(2026, time.June, 21, 12, 0, 0, 0, time.UTC)
	dawn := suncalc.GetTimes(date, 52, 0)[suncalc.Dawn].Value
	if dawn.IsZero() {
		t.Fatal("expected a civil dawn")
	}
	fields := make(map[string]any)
	addLightFields(fields, &model.ActivityData{HasGPS: true, StartLat: 52, StartedAt: dawn, EndedAt: dawn})
	if got, _ := fields["time_of_day"].([]string); !slices.Equal(got, []string{"buergerliche-daemmerung"}) {
		t.Fatalf("at dawn: %v", got)
	}
	if got := TimeOfDayPeriods(52, 0, dawn.Add(-time.Minute), dawn); !slices.Equal(got, []string{"nautische-daemmerung"}) {
		t.Fatalf("until dawn: %v", got)
	}
}
