package automation

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestSeededLightAndTemperatureRules(t *testing.T) {
	ctx := t.Context()
	pool := systemArtifactsTestPool(t)
	db := &database.DB{Pool: pool}
	userID := createTestUser(t, pool)
	if err := EnsureSystemArtifacts(ctx, db, userID); err != nil {
		t.Fatal(err)
	}
	saved, err := db.ListRules(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	byType := make(map[string]model.AutomationRule)
	for _, rule := range saved {
		if rule.IsSystem && rule.SystemType != nil {
			byType[*rule.SystemType] = rule
		}
	}
	night, frost := byType["nacht"], byType["frost"]
	if night.TriggerEvent != "on_import" || frost.TriggerEvent != "on_enrichment_complete" {
		t.Fatalf("unexpected triggers: night=%s frost=%s", night.TriggerEvent, frost.TriggerEvent)
	}
	t.Run("light", func(t *testing.T) {
		start := time.Date(2026, time.June, 21, 0, 30, 0, 0, time.UTC)
		for _, tc := range []struct {
			lat  float64
			want string
		}{{52, "matched"}, {60, "matched"}, {64, "no_match"}} {
			periods := enrichment.TimeOfDayPeriods(tc.lat, 0, start, start.Add(time.Hour))
			got := rules.Decide(night, map[string]any{"time_of_day": periods}, false)
			if got.Status != tc.want {
				t.Errorf("latitude %g, periods %v: got %+v, want %s", tc.lat, periods, got, tc.want)
			}
		}
	})
	t.Run("temperature", func(t *testing.T) {
		for _, tc := range []struct {
			weather, sensor any
			blocked         bool
			want            string
		}{
			{2.0, -1.0, false, "no_match"},
			{0.0, 1.0, false, "matched"},
			{nil, -1.0, false, "matched"},
			{2.0, -1.0, true, "matched"},
			{nil, nil, true, "skipped"},
			{nil, nil, false, "no_match"},
		} {
			input := map[string]any{"weather_temp_min_c": tc.weather, "min_temperature_c": tc.sensor}
			if tc.blocked {
				input["rule_unavailable_sources"] = []string{"weather"}
			}
			if got := rules.Decide(frost, input, false); got.Status != tc.want {
				t.Errorf("input %v: got %+v, want %s", input, got, tc.want)
			}
		}
	})
}
