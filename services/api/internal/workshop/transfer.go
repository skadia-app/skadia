package workshop

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// identityTransfer moves the recorded history of one identity onto another
// confirmed identity: openings, maintenance, readings and charges. Linking
// equipment to a part and merging duplicates share this core so both apply
// the same rules for duplicates and opening balances.
type identityTransfer struct {
	Source, Target Target
	// OpeningChoices selects "source" or "target" per metric when both
	// identities carry a different opening.
	OpeningChoices map[Metric]string
	EventChoices   []ConversionChoice
	// merge marks two records of the same kind. Their purchases are always
	// paired for review and a payer record follows the merged equipment.
	merge bool
	// zone is the workshop zone in effect when the transfer was confirmed.
	// Replay pairs events by calendar day in this zone. Nil in previews,
	// which use the current zone of the ledger.
	zone *time.Location
}

func (t identityTransfer) payer(id string) string {
	if t.merge && t.Source.Kind == GearTarget && id == t.Source.ID {
		return t.Target.ID
	}
	return id
}

// applyOpenings moves a single balance per metric. Both source operations
// remain in the journal. Reject a correction that invalidates a prior choice.
func (t identityTransfer) applyOpenings(p *Projection) error {
	from, to := p.Openings[t.Source], p.Openings[t.Target]
	selected := map[Metric]Opening{}
	for _, metric := range usageMetrics {
		a, hasA := from[metric]
		b, hasB := to[metric]
		choice := t.OpeningChoices[metric]
		if choice != "" && (!hasA || !hasB || choice != "source" && choice != "target") {
			return fmt.Errorf("unmatched opening choice for %s", metric)
		}
		if !hasA && !hasB {
			continue
		}
		if hasA && hasB && choice == "" && !sameOpening(a, b) {
			return fmt.Errorf("choose one opening for %s", metric)
		}
		if !hasB || choice == "source" {
			b = a
		}
		b.Target = t.Target
		selected[metric] = b
	}
	delete(p.Openings, t.Source)
	if len(selected) > 0 {
		p.Openings[t.Target] = selected
	}
	return nil
}

// UsageMetrics lists the metrics that carry opening balances.
func UsageMetrics() []Metric { return slices.Clone(usageMetrics) }

// OpeningChoiceNeeded reports whether two openings of one item disagree.
func OpeningChoiceNeeded(a, b Opening) bool { return !sameOpening(a, b) }

func sameOpening(a, b Opening) bool {
	return a.Value == b.Value && a.At.Equal(b.At) && a.Estimated == b.Estimated
}

// OpeningChoicesNeeded lists the metrics whose openings differ between the
// two identities. Each needs an explicit choice before the transfer.
func OpeningChoicesNeeded(p Projection, source, target Target) []Metric {
	var out []Metric
	for _, metric := range usageMetrics {
		a, hasA := p.Openings[source][metric]
		b, hasB := p.Openings[target][metric]
		if hasA && hasB && !sameOpening(a, b) {
			out = append(out, metric)
		}
	}
	return out
}

func (t identityTransfer) suspect(a, b ConversionEvent) bool {
	if t.merge && a.Kind == "posting" && b.Kind == "posting" && a.Key == string(CostPurchase) && b.Key == string(CostPurchase) {
		// One physical item has one purchase. Two recorded purchases of the
		// same item are reviewed as a pair whatever their dates or amounts.
		return true
	}
	return a.suspect(b)
}

// mergeEvents projects matching events once without destroying either
// source record. A suspected pair stays separate until explicitly resolved.
func (t identityTransfer) mergeEvents(events []ConversionEvent) ([]ConversionEvent, []ConversionConflict) {
	return t.pairEvents(events, nil)
}

// pairEvents applies the recorded decisions. Revised events were corrected
// after the confirmation: the decisions made then still hold for them, a
// pair that only their correction made suspect stays separate, and their
// corrected values win over the other record's.
func (t identityTransfer) pairEvents(events []ConversionEvent, revised map[LegacyReference]bool) ([]ConversionEvent, []ConversionConflict) {
	events = slices.Clone(events)
	for i := range events {
		events[i].PayerGearID = t.payer(events[i].PayerGearID)
	}
	slices.SortFunc(events, func(a, b ConversionEvent) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Record.Kind, b.Record.Kind), cmp.Compare(a.Record.ID, b.Record.ID))
	})
	out := slices.Clone(events)
	if err := validateConversionChoices(t.EventChoices); err != nil {
		return nil, []ConversionConflict{{Code: "conversionInvalidEventChoice"}}
	}
	decisions := map[conversionPair]string{}
	for _, e := range t.EventChoices {
		decisions[conversionPair{e.Source, e.Target}] = e.Decision
	}
	var issues []ConversionConflict
	removed := map[LegacyReference]bool{}
	var targets []int
	for i, e := range events {
		if e.Target == t.Target {
			targets = append(targets, i)
		}
	}
	for i, a := range events {
		if a.Target != t.Source {
			continue
		}
		out[i].Target = t.Target
		for _, j := range targets {
			b := events[j]
			if a.Kind != b.Kind {
				continue
			}
			k := conversionPair{a.Record, b.Record}
			decision, decided := decisions[k]
			late := revised[a.Record] || revised[b.Record]
			if !decided && (late || !t.suspect(a, b)) || decided && !late && !t.suspect(a, b) {
				continue
			}
			delete(decisions, k)
			if decision == "separate" {
				continue
			}
			if decision != "same" {
				issues = append(issues, ConversionConflict{Code: "conversionDuplicateEvent", Source: &a, Target: &b})
				continue
			}
			if !late && (a.differentAmount(b) || a.Currency != "" && b.Currency != "" && a.Currency != b.Currency || a.differentPayer(b)) {
				issues = append(issues, ConversionConflict{Code: "conversionCostConflict", Source: &a, Target: &b})
				continue
			}
			if b.Hundredths == nil {
				out[j].Hundredths = a.Hundredths
			}
			out[j].Amount = cmp.Or(b.Amount, a.Amount)
			out[j].Currency = cmp.Or(b.Currency, a.Currency)
			out[j].PayerGearID = cmp.Or(b.PayerGearID, a.PayerGearID)
			out[j].Storage = b.Storage || a.Storage
			if b.PostingID == "" {
				out[j].PostingID = a.PostingID
			} else {
				out[j].MergedPostingID = a.PostingID
			}
			out[j].DocumentIDs = unionIDs(a.DocumentIDs, b.DocumentIDs)
			removed[a.Record] = true
		}
	}
	if len(decisions) > 0 {
		issues = append(issues, ConversionConflict{Code: "conversionStaleEvent"})
	}
	return slices.DeleteFunc(out, func(e ConversionEvent) bool { return removed[e.Record] }), issues
}
