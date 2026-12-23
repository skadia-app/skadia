package workshop

import (
	"maps"
	"slices"
)

type CostImpact struct {
	PostingID string       `json:"postingId"`
	Before    *CostPosting `json:"before,omitempty"`
	After     *CostPosting `json:"after,omitempty"`
}

// CostChanges reports a correction once, even when both subject and payer
// are displayed, and exposes the retained evidence on a kept expense.
func CostChanges(before, after CostLedger) []CostImpact {
	ids := unionIDs(slices.Collect(maps.Keys(before.active)), slices.Collect(maps.Keys(after.active)))
	out := []CostImpact{}
	for _, id := range ids {
		a, was := before.active[id]
		b, is := after.active[id]
		if was && is && samePosting(a, b) {
			continue
		}
		change := CostImpact{PostingID: id}
		if was {
			change.Before = new(cloneCostPosting(a))
		}
		if is {
			change.After = new(cloneCostPosting(b))
		}
		out = append(out, change)
	}
	return out
}
