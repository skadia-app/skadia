package workshop

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

// A stored total that is no valid count does not hold the takeover back.
// It is treated as unknown: the usage recorded with the entry still counts,
// no opening balance carries it over, and a review point names the entry
// and metric until the user records a counter reading.
func TestLegacyInvalidStoredTotalBecomesReviewPoint(t *testing.T) {
	chain := legacyItem("chain", "bike", "")
	chain.InstalledAt = legacyAt(2)
	chain.Values = map[Metric]*float64{DistanceM: new(-1500.0), Uses: new(1.5)}
	tire := legacyItem("tire", "bike", "")
	tire.InstalledAt = legacyAt(2)
	tire.Values = map[Metric]*float64{DistanceM: new(90000.0)}
	bike := legacyItem("bike", "", "")
	bike.Values = map[Metric]*float64{MovingTimeS: new(-60.0)}
	ride := Assignment{GearID: "bike", ActivityID: "ride", StartedAt: legacyAt(5), DistanceM: new(20000.0), MovingTimeS: new(int64(3600))}

	r, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{bike, chain, tire}}, []Assignment{ride})
	if err != nil {
		t.Fatalf("takeover blocked: %v", err)
	}
	var points []LegacyConflict
	for _, c := range r.Conflicts {
		if c.Code == LegacyInvalidTotal {
			points = append(points, c)
		}
	}
	want := []LegacyConflict{
		{Target: bike.Target, Record: LegacyReference{"gear", "bike"}, Code: LegacyInvalidTotal, Source: "gear", Metric: MovingTimeS},
		{Target: chain.Target, Record: LegacyReference{"gear_components", "chain"}, Code: LegacyInvalidTotal, Source: "gear_components", Metric: DistanceM},
		{Target: chain.Target, Record: LegacyReference{"gear_components", "chain"}, Code: LegacyInvalidTotal, Source: "gear_components", Metric: Uses},
	}
	if !reflect.DeepEqual(points, want) {
		t.Fatalf("review points %+v", points)
	}
	// The invalid value itself is not compared with the recorded usage.
	if hasLegacyConflict(r, "balance_conflict") {
		t.Fatalf("invalid total reported as a balance conflict: %+v", r.Conflicts)
	}
	for _, o := range r.Openings {
		if o.Target != tire.Target {
			t.Fatalf("invalid total carried over: %+v", o)
		}
	}
	reading := func(target Target, m Metric) LegacyReading {
		i := slices.IndexFunc(r.Reconciliation, func(x LegacyReading) bool { return x.Target == target && x.Metric == m })
		if i < 0 {
			t.Fatalf("no reading for %s %s", target.ID, m)
		}
		return r.Reconciliation[i]
	}
	if got := reading(chain.Target, DistanceM); got.Source != "invalid" || *got.Stored != -1500 || got.Result == nil || *got.Result != 20000 {
		t.Fatalf("chain distance %+v", got)
	}
	if got := reading(chain.Target, Uses); got.Source != "invalid" || *got.Stored != 1.5 || got.Result == nil || *got.Result != 1 {
		t.Fatalf("chain uses %+v", got)
	}
	if got := reading(tire.Target, DistanceM); got.Source != "opening" || *got.Result != 90000 {
		t.Fatalf("valid sibling %+v", got)
	}
	// Before keeps the stored values the source sums hold; after counts the
	// recorded usage in their place.
	if r.Before.PartUsage[DistanceM] != 88500 || r.After.PartUsage[DistanceM] != 110000 ||
		r.Before.GearUsage[MovingTimeS] != -60 || r.After.GearUsage[MovingTimeS] != 3600 {
		t.Fatalf("before %+v after %+v", r.Before, r.After)
	}
	explained := map[[2]string]float64{}
	for _, e := range r.Explanations() {
		explained[[2]string{e.Scope, string(e.Metric)}] += e.Delta
		if e.Code == LegacyInvalidTotalRemoved && e.Count != 1 {
			t.Fatalf("explanation %+v", e)
		}
	}
	for _, check := range []struct {
		scope         string
		metric        Metric
		before, after map[Metric]float64
	}{
		{PartTarget, DistanceM, r.Before.PartUsage, r.After.PartUsage},
		{PartTarget, Uses, r.Before.PartUsage, r.After.PartUsage},
		{GearTarget, MovingTimeS, r.Before.GearUsage, r.After.GearUsage},
	} {
		if got, want := explained[[2]string{check.scope, string(check.metric)}], check.after[check.metric]-check.before[check.metric]; got != want {
			t.Fatalf("%s %s explained %v, changed %v", check.scope, check.metric, got, want)
		}
	}
}

// Totals beyond any representable sum still stop the takeover: nothing
// could show what they were.
func TestLegacyOverflowingTotalsStayUnbalanced(t *testing.T) {
	a, b := legacyItem("a", "", ""), legacyItem("b", "", "")
	a.Target.Kind, b.Target.Kind = PartTarget, PartTarget
	a.Values = map[Metric]*float64{DistanceM: new(1e308)}
	b.Values = map[Metric]*float64{DistanceM: new(1e308)}
	_, err := ReconcileLegacy(legacyAt(10), LegacyEvidence{Items: []LegacyItem{a, b}}, nil)
	assertUnbalanced(t, err, LegacyBalanceLoss)
}

// The review point of an invalid total ends with an opening balance of its
// metric on the entry; cancelling that opening opens it again.
func TestLegacyTotalOpenEndsWithACounterReading(t *testing.T) {
	chain := legacyItem("chain", "bike", "")
	chain.Values = map[Metric]*float64{DistanceM: new(-1500.0)}
	report, _ := legacyReport(t, LegacyEvidence{Items: []LegacyItem{legacyItem("bike", "", ""), chain}})
	data, err := json.Marshal(Effects{Legacy: &report.Takeover, Zone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	takeover := Operation{Kind: "takeover", ID: "initial", RequestID: "r1", Sequence: 1, Source: "legacy", At: report.At, Version: 1, Target: Target{"account", "owner"}, Data: data}
	p, err := Replay([]Operation{takeover})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(p.Legacy.Conflicts, func(c LegacyConflict) bool { return c.Code == LegacyInvalidTotal })
	if i < 0 {
		t.Fatalf("review point not stored: %+v", p.Legacy.Conflicts)
	}
	point := p.Legacy.Conflicts[i]
	if !p.NewLegacyReview(UsageIndex{}, nil).Open(point) {
		t.Fatal("closed before any reading")
	}

	time := Operation{Kind: "opening", ID: "time", RequestID: "r2", Sequence: 2, Source: "manual", At: report.At, Version: 1, Target: chain.Target, Data: json.RawMessage(`{"balances":{"moving_time_s":3600}}`)}
	if p, err = Replay([]Operation{takeover, time}); err != nil || !p.NewLegacyReview(UsageIndex{}, nil).Open(point) {
		t.Fatalf("a reading of another metric closed the point: %v", err)
	}
	reading := Operation{Kind: "opening", ID: "reading", RequestID: "r3", Sequence: 3, Source: "manual", At: legacyAt(12), Version: 1, Target: chain.Target, Data: json.RawMessage(`{"balances":{"distance_m":420000}}`)}
	if p, err = Replay([]Operation{takeover, time, reading}); err != nil || p.NewLegacyReview(UsageIndex{}, nil).Open(point) {
		t.Fatalf("still open after the reading: %v", err)
	}
	cancel := Operation{Kind: "cancel", ID: "undo", RequestID: "r4", Sequence: 4, Source: "manual", At: legacyAt(12), Version: 1, Target: chain.Target, Data: json.RawMessage(`{}`), Supersedes: reading.ID}
	if p, err = Replay([]Operation{takeover, time, reading, cancel}); err != nil || !p.NewLegacyReview(UsageIndex{}, nil).Open(point) {
		t.Fatalf("closed after the reading was cancelled: %v", err)
	}
}

// The totals of rotating chains counted every ride of their bike, so the
// takeover splits them. Adding the shares again may differ from the stored
// total in the last bits; that is no loss.
func TestLegacyRotationSharesAddUpDespiteRounding(t *testing.T) {
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 2))
		var rides []Assignment
		var total float64
		for n := range 9 {
			distance := 1000 * r.Float64()
			total += distance
			rides = append(rides, Assignment{AssignmentID: fmt.Sprint(n), ActivityID: fmt.Sprint(n), GearID: "bike", RoleKey: "primary",
				StartedAt: legacyAt(1 + n).Add(time.Hour), DistanceM: &distance})
		}
		chain := func(id string) LegacyItem {
			item := legacyItem(id, "bike", "")
			item.InstalledAt, item.Values = legacyAt(1), map[Metric]*float64{DistanceM: &total}
			return item
		}
		e := LegacyEvidence{Items: []LegacyItem{legacyItem("bike", "", ""), chain("a"), chain("b")},
			Rotations: []LegacyRotation{{ID: "r", GearID: "bike", Name: "Chains"}},
			Members: []LegacyMember{{ID: "m1", GroupID: "r", PartID: "a", Position: 1, Active: new(false), LastSwappedAt: legacyAt(5)},
				{ID: "m2", GroupID: "r", PartID: "b", Position: 2, Active: new(true)}}}
		report, err := ReconcileLegacy(legacyAt(20), e, rides)
		if err != nil {
			t.Fatalf("account %d: %v", seed, err)
		}
		if got := report.After.PartUsage[DistanceM]; !sameLegacyTotal(total, got) {
			t.Fatalf("account %d: the chains rode %v together, want %v", seed, got, total)
		}
	}
}
