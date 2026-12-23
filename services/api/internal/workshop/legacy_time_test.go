package workshop

import (
	"slices"
	"testing"
)

// Stored hours that still include pauses are no usage without a ride: they
// leave every other total exact and open no review point. More uses than
// recorded rides still leave the balance open.
func TestLegacyHoursWithPausesAreRecounted(t *testing.T) {
	ride := func(id string, day int, elapsed *int64) Assignment {
		return Assignment{GearID: "bike", ActivityID: id, StartedAt: legacyAt(day), DistanceM: new(20000.0), MovingTimeS: new(int64(3600)), ElapsedTimeS: elapsed}
	}
	rides := []Assignment{ride("one", 5, new(int64(3700))), ride("two", 6, new(int64(3600)))}
	for name, tt := range map[string]struct {
		uses, elapsed float64
		recounted     bool
	}{
		"pauses included":      {2, 9000, true},
		"duration was unknown": {2, 3700, true},
		"further ride":         {3, 9000, false},
	} {
		t.Run(name, func(t *testing.T) {
			bike := legacyItem("bike", "", "")
			bike.Values = map[Metric]*float64{DistanceM: new(40000.0), MovingTimeS: new(7200.0), ElapsedTimeS: new(tt.elapsed), Uses: new(tt.uses)}
			r, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{bike}}, rides)
			if err != nil {
				t.Fatal(err)
			}
			opened := slices.ContainsFunc(r.Openings, func(o LegacyOpening) bool { return o.Metric == ElapsedTimeS })
			if opened == tt.recounted {
				t.Fatalf("openings %+v", r.Openings)
			}
			if tt.recounted && hasLegacyConflict(r, "balance_conflict") {
				t.Fatalf("conflicts %+v", r.Conflicts)
			}
			if got := r.After.GearUsage[ElapsedTimeS]; tt.recounted && got != 7300 {
				t.Fatalf("hours after the takeover: %v", got)
			}
			explained := slices.ContainsFunc(r.Explanations(), func(e LegacyExplanation) bool {
				return e.Code == LegacyTimeRecounted && e.Delta == 7300-tt.elapsed && e.Count == 1
			})
			if explained != tt.recounted {
				t.Fatalf("explanations %+v", r.Explanations())
			}
		})
	}
}
