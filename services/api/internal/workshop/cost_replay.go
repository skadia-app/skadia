package workshop

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

// Operations maps each editable posting or receipt to its current version.
// Imported records have no operation until their first correction.
type CostLedger struct {
	Ledger
	Operations        map[string]string
	ReceiptOperations map[string]string
	active            map[string]CostPosting
}

type costReplay struct {
	postings        map[string]CostPosting
	receipts        map[string]CostReceipt
	versions        map[string]costVersion
	decisions       map[string]CostCancellation
	decisionTargets map[string]Target
	serviceOrigins  map[string]Target
	legacyServices  map[string]bool
	input           LedgerInput
	ledger          CostLedger
}

type costVersion struct {
	change  *CostChange
	posting CostPosting
}

// buildCosts uses recorded order to follow immutable version chains and
// validates dependencies against the final state of the complete request.
func buildCosts(j decodedJournal, legacy []LegacyCost, zone string, services ServiceLedger, imported ...LegacyServiceEvent) (CostLedger, error) {
	var empty CostLedger
	b := costReplay{postings: map[string]CostPosting{}, receipts: map[string]CostReceipt{},
		decisions: map[string]CostCancellation{}, decisionTargets: map[string]Target{},
		serviceOrigins: map[string]Target{}, legacyServices: map[string]bool{}, versions: map[string]costVersion{},
		ledger: CostLedger{Operations: map[string]string{}, ReceiptOperations: map[string]string{}, active: map[string]CostPosting{}}}
	if err := b.importCosts(legacy, zone, imported); err != nil {
		return empty, err
	}
	for _, e := range imported {
		b.serviceOrigins[e.ID] = Target{PartTarget, e.PartID}
		b.legacyServices[e.ID] = true
	}
	for _, e := range services.Events {
		b.serviceOrigins[e.ID] = e.Target
	}
	// A kept posting must still point to a real cancelled event.
	maps.Copy(b.serviceOrigins, services.origins)
	for _, op := range j.recorded {
		if err := b.record(op, j.effects[op.ID].Cost); err != nil {
			return empty, contradiction(fmt.Errorf("cost operation %q: %w", op.ID, err), op.entry())
		}
	}
	for _, op := range j.active {
		if op.Kind == "cost" {
			if err := b.apply(op, b.versions[op.ID]); err != nil {
				return empty, contradiction(err, op.entry())
			}
		}
	}
	return b.finish(services)
}

func (b *costReplay) record(op Operation, c *CostChange) error {
	prev, wasCost := b.versions[op.Supersedes]
	if op.Kind != "cost" {
		if !wasCost {
			return nil
		}
		if op.Kind != "cancel" {
			return fmt.Errorf("cost replaced by unrelated action")
		}
		if p := prev.posting; p.ID != "" && prev.change.Posting.Legacy == nil {
			b.postings[p.ID] = p
			b.input.Reversals = append(b.input.Reversals, p.ID)
		}
		return nil
	}
	if op.Supersedes != "" && !wasCost {
		return fmt.Errorf("invalid cost predecessor")
	}
	v := costVersion{change: c}
	if c.Posting != nil {
		p := c.Posting.posting(op)
		var original CostPosting
		if wasCost {
			original = prev.posting
			if original.ID == "" || !sameCostSource(c.Posting.Legacy, prev.change.Posting.Legacy) {
				return fmt.Errorf("incompatible posting correction")
			}
		} else if c.Posting.Legacy != nil {
			original = b.postings[p.ID]
			if original.ID == "" {
				return fmt.Errorf("unrecognized cost source")
			}
		}
		if original.ID != "" {
			if original.Kind != p.Kind || original.Target != p.Target || original.ServiceID != p.ServiceID {
				return fmt.Errorf("posting changed subject, kind or service")
			}
			p.ID = original.ID
			var err error
			if p, err = CorrectCostPosting(original, p); err != nil {
				return err
			}
		}
		p.SourceIDs = unionIDs(p.SourceIDs, []string{op.ID})
		v.posting = p
	} else if wasCost && (c.Receipt == nil || prev.change.Receipt == nil || c.Receipt.ID != prev.change.Receipt.ID) {
		return fmt.Errorf("incompatible cost correction")
	}
	b.versions[op.ID] = v
	return nil
}

func sameCostSource(a, b *LegacyReference) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (b *costReplay) apply(op Operation, v costVersion) error {
	c := v.change
	switch {
	case c.Posting != nil:
		p := v.posting
		if p.ServiceID != "" && b.legacyServices[p.ServiceID] != (c.Posting.LegacyServiceID != "") {
			return fmt.Errorf("incorrect service reference kind")
		}
		if b.ledger.Operations[p.ID] != "" {
			return fmt.Errorf("conflicting cost corrections")
		}
		b.ledger.Operations[p.ID] = op.ID
		b.postings[p.ID] = p
	case c.Receipt != nil:
		r := *c.Receipt
		if b.ledger.ReceiptOperations[r.ID] != "" {
			return fmt.Errorf("conflicting receipt definitions")
		}
		b.ledger.ReceiptOperations[r.ID] = op.ID
		b.receipts[r.ID] = r
	case c.Decision != nil:
		d := c.Decision
		if b.decisions[d.PostingID] != "" {
			return fmt.Errorf("conflicting posting decisions")
		}
		b.decisions[d.PostingID] = d.Action
		b.decisionTargets[d.PostingID] = op.Target
	case c.Duplicate != nil:
		b.input.Duplicates = append(b.input.Duplicates, *c.Duplicate)
	}
	return nil
}

func (b *costReplay) entry(p CostPosting) ContradictingEntry {
	return ContradictingEntry{OperationID: b.ledger.Operations[p.ID], Target: p.Target, at: p.At}
}

func (b *costReplay) finish(services ServiceLedger) (CostLedger, error) {
	var empty CostLedger
	events := map[string]Target{}
	for _, e := range services.Events {
		events[e.ID] = e.Target
	}
	for id, action := range b.decisions {
		p, ok := b.postings[id]
		if !ok || (b.decisionTargets[id].Kind != "account" && b.decisionTargets[id] != p.Target) {
			return empty, fmt.Errorf("unknown or unrelated posting decision")
		}
		if action == ReverseCost {
			b.input.Reversals = append(b.input.Reversals, id)
		} else {
			if p.ServiceID == "" || events[p.ServiceID].ID != "" || !services.matchesTarget(b.serviceOrigins[p.ServiceID], p.Target) {
				return empty, fmt.Errorf("keep requires a cancelled service")
			}
			p.ServiceID = ""
			b.postings[id] = p
		}
	}
	for _, p := range b.postings {
		for _, id := range unionIDs(p.ReceiptIDs, []string{p.ChargeReceiptID}) {
			if id == "" {
				continue
			}
			r := b.receipts[id]
			r.ID = id
			if b.ledger.Operations[p.ID] != "" {
				r.Ambiguous = false
			}
			b.receipts[id] = r
		}
		b.input.Postings = append(b.input.Postings, p)
	}
	b.input.Receipts = slices.Collect(maps.Values(b.receipts))
	ledger, err := BuildLedger(b.input)
	if err != nil {
		return empty, err
	}
	billed := map[string]string{} // posting of each service
	for _, p := range ledger.postings {
		if ledger.reversed[p.ID] {
			continue
		}
		if p.ServiceID != "" {
			if !services.matchesTarget(events[p.ServiceID], p.Target) {
				return empty, contradiction(fmt.Errorf("posting %q requires its service or a cancellation decision", p.ID), b.entry(p))
			}
			if p.State == CostBooked {
				if billed[p.ServiceID] != "" {
					return empty, contradiction(fmt.Errorf("service %q already billed", p.ServiceID), b.entry(p), b.entry(b.postings[billed[p.ServiceID]]))
				}
				billed[p.ServiceID] = p.ID
			}
		}
		b.ledger.active[p.ID] = p
	}
	b.ledger.Ledger = ledger
	return b.ledger, nil
}

// ServicePostings returns the postings that charge a service entry.
func (l CostLedger) ServicePostings(serviceID string) []CostPosting {
	var out []CostPosting
	for _, id := range slices.Sorted(maps.Keys(l.active)) {
		if p := l.active[id]; p.ServiceID == serviceID {
			out = append(out, p)
		}
	}
	return out
}

// ValidateWork binds additional charges to their subject. A funded refill
// may add labor but cannot book material already paid for at purchase.
func (l CostLedger) ValidateWork(partID, purchaseGearID, fundingPostingID string, postingIDs []string, at time.Time) error {
	if fundingPostingID != "" {
		p, ok := l.active[fundingPostingID]
		if !ok || p.Kind != CostPurchase || p.State != CostBooked || p.At.IsZero() || p.At.After(at) ||
			purchaseGearID != "" && p.Target != (Target{GearTarget, purchaseGearID}) {
			return fmt.Errorf("invalid source purchase")
		}
	}
	for _, id := range postingIDs {
		p, ok := l.active[id]
		if !ok || p.Target != (Target{PartTarget, partID}) || fundingPostingID != "" && p.Kind != CostService {
			return fmt.Errorf("invalid work posting")
		}
	}
	return nil
}

// LegacyCostOpen reports whether the cost a review point of the takeover
// names still lacks what the point asks for. A receipt stays under review
// until a booking classifies it; an imported amount until it has a date or
// a currency. A reversed or merged amount needs nothing any more. Points
// of other causes are not cost points and stay open.
func (l CostLedger) LegacyCostOpen(c LegacyConflict) bool {
	switch c.Code {
	case "cost_review":
		r, ok := l.receipts[c.Record.ID]
		return !ok || r.Ambiguous
	case "cost_date", "cost_currency":
		p, ok := l.active[c.Record.JournalID()]
		if !ok {
			return false
		}
		if c.Code == "cost_date" {
			return p.At.IsZero() && p.State != CostIncluded
		}
		return p.Amount != "" && !currencies.Known(p.Currency)
	}
	return true
}
