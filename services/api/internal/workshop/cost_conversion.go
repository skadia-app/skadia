package workshop

import (
	"cmp"
	"fmt"
	"maps"
	"math/big"
	"slices"
)

func (e ConversionEvent) decimalAmount() string {
	if e.Amount != "" {
		return e.Amount
	}
	if e.Hundredths != nil {
		return costDecimal(big.NewRat(*e.Hundredths, 100), 2)
	}
	return ""
}

func (e ConversionEvent) differentAmount(other ConversionEvent) bool {
	a, b := e.decimalAmount(), other.decimalAmount()
	if a == "" || b == "" {
		return false
	}
	if normalizeMoney(&a, &e.Currency) != nil || normalizeMoney(&b, &other.Currency) != nil {
		return true
	}
	return a != b
}

func (e ConversionEvent) differentPayer(other ConversionEvent) bool {
	if e.PayerGearID == "" && !e.Storage || other.PayerGearID == "" && !other.Storage {
		return false
	}
	return e.PayerGearID != other.PayerGearID || e.Storage != other.Storage
}

func compatibleConversionCosts(a, b CostPosting) bool {
	if a.Kind != b.Kind || a.FundingPostingID != b.FundingPostingID || a.Amount != "" && b.Amount != "" && a.Amount != b.Amount ||
		a.Currency != "" && b.Currency != "" && a.Currency != b.Currency {
		return false
	}
	if a.State == CostIncluded && b.State == CostBooked || b.State == CostIncluded && a.State == CostBooked {
		return false
	}
	x := ConversionEvent{PayerGearID: a.PayerGearID, Storage: a.Storage}
	y := ConversionEvent{PayerGearID: b.PayerGearID, Storage: b.Storage}
	return !x.differentPayer(y)
}

func costRecord(id string) LegacyReference {
	if ref, err := ParseLegacyID(id); err == nil && ref != nil {
		return *ref
	}
	return LegacyReference{Kind: operationRecord, ID: id}
}

// ConversionEvents enriches the service being reconciled with its exact
// expense. A single decision then reconciles the service and its charge.
// Additional, independently recorded evidence keeps its own identity.
func (l CostLedger) ConversionEvents(events []ConversionEvent) []ConversionEvent {
	out := slices.Clone(events)
	services := map[string]int{}
	for i, e := range out {
		if e.Kind == "service" {
			services[e.Record.ID] = i
		}
	}
	// Attach the financial posting before any proof-only service entries.
	for _, booked := range []bool{true, false} {
		for _, p := range l.postings {
			if l.reversed[p.ID] || (p.State == CostBooked) != booked {
				continue
			}
			i, ok := services[p.ServiceID]
			if !ok || out[i].PostingID != "" {
				i = len(out)
				out = append(out, ConversionEvent{Record: costRecord(p.ID), Target: p.Target, Kind: "posting", Key: string(p.Kind), At: p.At})
			}
			e := &out[i]
			if op := l.Operations[p.ID]; op != "" {
				e.revisions = append(e.revisions, op)
			}
			e.PostingID = p.ID
			e.Amount, e.Currency, e.PayerGearID, e.Storage = p.Amount, p.Currency, p.PayerGearID, p.Storage
			e.DocumentIDs = unionIDs(e.DocumentIDs, p.ReceiptIDs)
		}
	}
	return out
}

// A merged equipment record also stops paying for anything. Its charges
// keep their recorded payer in the journal and follow the merged equipment.
func (l CostLedger) applyTransfer(t identityTransfer, resolved []ConversionEvent) (CostLedger, error) {
	var empty CostLedger
	source, target := t.Source, t.Target
	aliases := maps.Clone(l.Aliases)
	if aliases == nil {
		aliases = map[string]string{}
	}
	services := t.mergedServices(resolved)
	input := l.reversedPostings(t)
	out := CostLedger{Aliases: aliases, Operations: maps.Clone(l.Operations), ReceiptOperations: l.ReceiptOperations, active: map[string]CostPosting{}}
	seen := map[string]bool{}
	for _, e := range resolved {
		if e.PostingID == "" {
			continue
		}
		p, ok := l.active[e.PostingID]
		if !ok || seen[p.ID] {
			return empty, fmt.Errorf("unknown or repeated conversion posting")
		}
		seen[p.ID] = true
		if p.Target == source {
			p.Target = target
		}
		p.PayerGearID = t.payer(p.PayerGearID)
		if p.Target != e.Target {
			return empty, fmt.Errorf("unrelated conversion posting")
		}
		if next := services[p.ServiceID]; next != "" {
			p.ServiceID = next
		}
		if err := l.combinePosting(t, e, &p, &out, seen); err != nil {
			return empty, err
		}
		input.Postings = append(input.Postings, p)
	}
	if len(seen) != len(l.active) {
		return empty, fmt.Errorf("missing conversion posting")
	}
	for i := range input.Postings {
		p := &input.Postings[i]
		if canonical := aliases[p.FundingPostingID]; canonical != "" {
			p.FundingPostingID = canonical
		}
	}
	return out.withConvertedPostings(input)
}

func (out CostLedger) withConvertedPostings(input LedgerInput) (CostLedger, error) {
	var empty CostLedger
	var err error
	out.Ledger, err = BuildLedger(input)
	if err != nil {
		return empty, err
	}
	billed := map[string]bool{}
	for _, p := range out.postings {
		if out.reversed[p.ID] {
			continue
		}
		if p.ServiceID != "" && p.State == CostBooked {
			if billed[p.ServiceID] {
				return empty, fmt.Errorf("converted service billed twice")
			}
			billed[p.ServiceID] = true
		}
		out.active[p.ID] = p
	}
	return out, nil
}

func (t identityTransfer) mergedServices(resolved []ConversionEvent) map[string]string {
	services := map[string]string{}
	serviceTargets := map[LegacyReference]bool{}
	for _, event := range resolved {
		if event.Kind == "service" {
			serviceTargets[event.Record] = true
		}
	}
	for _, d := range t.EventChoices {
		if d.Decision == "same" && serviceTargets[d.Target] {
			services[d.Source.ID] = d.Target.ID
		}
	}
	return services
}

func (l CostLedger) reversedPostings(t identityTransfer) LedgerInput {
	source, target := t.Source, t.Target
	input := LedgerInput{Receipts: l.Receipts()}
	for _, p := range l.postings {
		if l.reversed[p.ID] {
			if t.merge && p.Target == source {
				p.Target = target
			}
			input.Postings = append(input.Postings, p)
			input.Reversals = append(input.Reversals, p.ID)
		}
	}
	return input
}

func (l CostLedger) combinePosting(t identityTransfer, e ConversionEvent, p *CostPosting, out *CostLedger, seen map[string]bool) error {
	source, target := t.Source, t.Target
	if e.MergedPostingID != "" {
		old, ok := l.active[e.MergedPostingID]
		old.PayerGearID = t.payer(old.PayerGearID)
		if !ok || seen[old.ID] || old.Target != source || p.Target != target || !compatibleConversionCosts(old, *p) {
			return fmt.Errorf("incompatible conversion posting")
		}
		seen[old.ID] = true
		out.Aliases[old.ID] = p.ID
		delete(out.Operations, old.ID)
		if p.Amount == "" && old.Amount != "" {
			p.State, p.Amount = old.State, old.Amount
		}
		if p.At.IsZero() {
			p.At = old.At
		}
		p.Currency = cmp.Or(p.Currency, old.Currency)
		p.PayerGearID = cmp.Or(p.PayerGearID, old.PayerGearID)
		p.Storage = p.Storage || old.Storage
		p.SourceIDs = unionIDs(p.SourceIDs, old.SourceIDs)
		p.ReceiptIDs = unionIDs(p.ReceiptIDs, old.ReceiptIDs)
	}
	return nil
}
