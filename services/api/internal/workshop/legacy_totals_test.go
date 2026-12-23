package workshop

import "testing"

// A stored total summed in another order than the recomputed one may differ
// in the last bits. That is no missing ride: no opening and no conflict.
func TestLegacyTotalsToleratesSummationOrder(t *testing.T) {
	// Sum at run time: constant expressions are exact.
	sum := func(values ...float64) float64 {
		var total float64
		for _, v := range values {
			total += v
		}
		return total
	}
	for _, tc := range []struct {
		name    string
		stored  float64
		rides   []float64
		opening bool
	}{
		{"recomputed larger", sum(0.3, 0.2, 0.1), []float64{0.1, 0.2, 0.3}, false},
		{"recomputed smaller", sum(0.1, 0.2, 0.3), []float64{0.3, 0.2, 0.1}, false},
		{"real difference", 0.7, []float64{0.1, 0.2, 0.3}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bike := legacyItem("bike", "", "")
			stored := tc.stored
			bike.Values = map[Metric]*float64{DistanceM: &stored}
			var rows []Assignment
			for i, v := range tc.rides {
				rows = append(rows, Assignment{GearID: "bike", ActivityID: string(rune('a' + i)), StartedAt: legacyAt(i + 1), DistanceM: new(v)})
			}
			r, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{bike}}, rows)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(r.Openings) > 0; got != tc.opening {
				t.Errorf("opening = %v, want %v: %+v", got, tc.opening, r.Openings)
			}
			if hasLegacyConflict(r, "balance_conflict") {
				t.Errorf("unexpected balance conflict: %+v", r.Conflicts)
			}
		})
	}
}
