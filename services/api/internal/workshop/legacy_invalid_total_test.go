package workshop

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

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
