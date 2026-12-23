package workshop

import (
	"slices"
	"testing"
	"time"
)

// A confirmed share splits the opening it was recorded with. A merge that
// keeps the primary's opening drops the source's shares with the discarded
// opening; one that keeps the source's opening keeps them.
func TestMergeOpeningChoiceCarriesItsShares(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	since := t0.Add(-24 * time.Hour)
	source, primary := Target{PartTarget, "chain-a"}, Target{PartTarget, "chain-b"}
	history := []Operation{
		mergeTestOp(t, 1, "chain-a", t0.Add(-48*time.Hour), "create", source, mergeTestIdentity(source, "bike.chain")),
		mergeTestOp(t, 2, "chain-b", t0.Add(-48*time.Hour), "create", primary, mergeTestIdentity(primary, "bike.chain")),
		mergeTestOp(t, 3, "open-a", t0, "opening", source, Effects{Balances: map[Metric]float64{DistanceM: 300000}}),
		mergeTestOp(t, 4, "share-a", t0, "share", source, Effects{Since: since, Balances: map[Metric]float64{DistanceM: 1000}}),
		mergeTestOp(t, 5, "open-b", t0.Add(time.Minute), "opening", primary, Effects{Balances: map[Metric]float64{DistanceM: 320000}}),
	}
	for choice, want := range map[string]float64{"primary": 0, "source": 1000} {
		m := Merge{PrimaryID: primary.ID, OpeningChoices: map[Metric]string{DistanceM: choice}}
		p, err := Replay(append(slices.Clone(history), mergeTestOp(t, 6, "merge", t0.Add(time.Hour), "merge", source, Effects{Merge: &m})))
		if err != nil {
			t.Fatalf("%s: %v", choice, err)
		}
		if got := p.Confirmed(primary, since)[DistanceM]; got != want {
			t.Fatalf("%s: confirmed share %v, want %v", choice, got, want)
		}
	}
}
