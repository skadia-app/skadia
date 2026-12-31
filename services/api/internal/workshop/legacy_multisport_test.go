package workshop

import (
	"math"
	"slices"
	"testing"
	"time"
)

// Stored totals from before the leg rule counted a multisport activity and its
// legs. The takeover replaces them by the history. A total with a further use
// that no activity explains stays as the opening balance.
func TestLegacyMultisportDoubleCountIsRemoved(t *testing.T) {
	activity := func(id, parent string, distance float64, seconds int64) Assignment {
		return Assignment{GearID: "bike", ActivityID: id, ParentID: parent, StartedAt: legacyAt(5), DistanceM: &distance, MovingTimeS: &seconds, ElapsedTimeS: &seconds}
	}
	rows := []Assignment{
		activity("race", "", 50000, 7000), activity("first leg", "race", 20000, 3000), activity("second leg", "race", 18000, 2800),
		activity("ride", "", 12000, 1800),
	}
	for name, tt := range map[string]struct {
		distance, elapsed, uses float64
		opened                  bool
	}{
		"counted twice":           {100000, 14600, 4, false},
		"with pauses in the time": {100000, 16000, 4, false},
		"further distance":        {130000, 16000, 5, true},
	} {
		t.Run(name, func(t *testing.T) {
			totals := map[Metric]*float64{DistanceM: &tt.distance, MovingTimeS: new(14600.0), ElapsedTimeS: &tt.elapsed, Uses: &tt.uses}
			bike, wheel := legacyItem("bike", "", ""), legacyItem("wheel", "bike", "")
			bike.Values, wheel.Values, wheel.InstalledAt = totals, totals, legacyAt(1)
			r, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{bike, wheel}}, rows)
			if err != nil {
				t.Fatal(err)
			}
			for scope, after := range map[string]map[Metric]float64{GearTarget: r.After.GearUsage, PartTarget: r.After.PartUsage} {
				opened := slices.ContainsFunc(r.Openings, func(o LegacyOpening) bool { return o.Target.Kind == scope && o.Metric == DistanceM })
				if opened != tt.opened {
					t.Errorf("%s: opening balance %t, want %t: %+v", scope, opened, tt.opened, r.Openings)
				}
				if tt.opened {
					continue
				}
				if after[DistanceM] != 50000 || after[MovingTimeS] != 7600 || after[ElapsedTimeS] != 7600 || after[Uses] != 2 {
					t.Errorf("%s after the takeover: %v", scope, after)
				}
				if !slices.Contains(r.Explanations(), LegacyExplanation{Scope: scope, Metric: DistanceM, Code: LegacyMultisportDoubleCount, Delta: -50000, Count: 1}) {
					t.Errorf("%s: explanations %+v", scope, r.Explanations())
				}
			}
		})
	}
}

// A race of three rides with gear on only one of them: the whole may stand for
// the other two, so its distance is not taken for a double count.
func TestLegacyMultisportKeepsTotalForLegWithoutGear(t *testing.T) {
	distances := []float64{100000, 40000}
	rows := []Assignment{
		{GearID: "bike", ActivityID: "race", StartedAt: legacyAt(5), DistanceM: &distances[0]},
		{GearID: "bike", ActivityID: "leg", ParentID: "race", StartedAt: legacyAt(5), DistanceM: &distances[1]},
	}
	for name, open := range map[string][]string{"all legs have gear": nil, "a leg has none": {"race"}} {
		t.Run(name, func(t *testing.T) {
			bike := legacyItem("bike", "", "")
			bike.Values = map[Metric]*float64{DistanceM: new(140000.0), Uses: new(2.0)}
			r, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{bike}, OpenLegs: open}, rows)
			if err != nil {
				t.Fatal(err)
			}
			want := 40000.0
			if open != nil {
				want = 140000
			}
			if got := r.After.GearUsage[DistanceM]; got != want {
				t.Errorf("distance after the takeover %.0f m, want %.0f", got, want)
			}
		})
	}
}

// The number of uses alone proves nothing: here it only happens to equal the
// activity plus its leg, while the distance shows another history.
func TestLegacyMultisportNeedsMoreThanTheUses(t *testing.T) {
	for name, tt := range map[string]struct{ whole, leg, stored float64 }{
		"another distance": {50000, 20000, 95000},
		"no distance":      {0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) { checkUsesAlone(t, tt.whole, tt.leg, tt.stored) })
	}
}

func checkUsesAlone(t *testing.T, whole, leg, stored float64) {
	t.Helper()
	distances := []float64{whole, leg}
	rows := []Assignment{
		{GearID: "bike", ActivityID: "race", StartedAt: legacyAt(5), DistanceM: &distances[0]},
		{GearID: "bike", ActivityID: "leg", ParentID: "race", StartedAt: legacyAt(5), DistanceM: &distances[1]},
	}
	bike := legacyItem("bike", "", "")
	bike.Values = map[Metric]*float64{DistanceM: &stored, Uses: new(2.0)}
	r, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{bike}}, rows)
	if err != nil {
		t.Fatal(err)
	}
	if r.After.GearUsage[Uses] != 2 || r.After.GearUsage[DistanceM] != stored {
		t.Errorf("after the takeover: %v, want the stored totals", r.After.GearUsage)
	}
}

func TestSeparateActivitiesKeepsOpenLegsAndInput(t *testing.T) {
	rows := []Assignment{
		{ActivityID: "ride"},
		{ActivityID: "first", ParentID: "open"},
		{ActivityID: "second", ParentID: "closed"},
		{ActivityID: "third", ParentID: "closed"},
	}
	if got := separateActivities(rows, []string{"open", "closed"}); got != nil {
		t.Fatalf("no legs to separate: %v", got)
	}
	if got := separateActivities(rows[:1], nil); got != nil {
		t.Fatalf("no linked leg: %v", got)
	}
	original, want := slices.Clone(rows), slices.Clone(rows)
	want[2].ParentID, want[3].ParentID = "", ""
	got := separateActivities(rows, []string{"open", "open"})
	if !slices.Equal(got, want) || !slices.Equal(rows, original) {
		t.Fatalf("separated = %v; input = %v", got, rows)
	}
}

func TestLegacyApartCountersAreOnlyReadForEligibleMetrics(t *testing.T) {
	target := Target{GearTarget, "bike"}
	// The older history is numerically unusable. It must not be queried
	// until a complete, larger stored value needs an explanation.
	uses := []Use{
		{Target: target, ActivityUsage: &ActivityUsage{ActivityID: "one", StartedAt: legacyAt(5), distance: Reading{math.MaxFloat64, Recorded}}},
		{Target: target, ActivityUsage: &ActivityUsage{ActivityID: "two", StartedAt: legacyAt(6), distance: Reading{math.MaxFloat64, Recorded}}},
	}
	history := legacyUsage{apart: new(NewUsageIndex(uses, time.UTC))}
	counters := legacyItemCounters{counted: map[Metric]Counter{Uses: {Value: 1, Complete: true}, DistanceM: {Value: 1, Complete: true}}}
	item := LegacyItem{Target: target, Values: map[Metric]*float64{Uses: new(1.0), DistanceM: new(1.0)}}
	r := LegacyReport{At: legacyAt(10)}
	if same, err := r.sameLegacyUses(history, item, &counters); err != nil || !same {
		t.Fatalf("same uses = %v, %v", same, err)
	}
	if double, source, err := r.doubleCount(history, item, DistanceM, *item.Values[DistanceM], &counters); err != nil || double != 0 || source != "rotation" || counters.apart != nil {
		t.Fatalf("ineligible reading = %v, %q, %v", double, source, err)
	}
	item.Values[DistanceM] = new(2.0)
	if _, _, err := r.doubleCount(history, item, DistanceM, *item.Values[DistanceM], &counters); err == nil || err.Error() != "overflow in distance_m counter" {
		t.Fatalf("eligible reading should report the original counter error, got %v", err)
	}
}
