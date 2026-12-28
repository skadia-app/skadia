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
	// Aliases retains the other evidence even after a shared posting is reversed.
	Aliases map[string]string
	active  map[string]CostPosting
}

type costReplay struct {
	postings       map[string]CostPosting
	receipts       map[string]CostReceipt
	versions       map[string]costVersion
	decisions      map[string]costSettlement
	serviceOrigins map[string]Target
	legacyServices map[string]bool
	input          LedgerInput
	ledger         CostLedger
}

type costSettlement struct {
	keep, reverse Operation
}

type costVersion struct {
	change  *CostChange
	posting CostPosting
}

// buildCosts uses recorded order to follow immutable version chains and
// validates dependencies against the final state of the complete request.
func (r *careReplay) buildCosts(j decodedJournal, legacy []LegacyCost, zone string, services ServiceLedger, imported ...LegacyServiceEvent) (CostLedger, error) {
	var empty CostLedger
	b := costReplay{postings: map[string]CostPosting{}, receipts: map[string]CostReceipt{},
		decisions:      map[string]costSettlement{},
		serviceOrigins: map[string]Target{}, legacyServices: map[string]bool{}, versions: r.costVersions,
		ledger: CostLedger{Aliases: r.previous.Costs.Aliases, Operations: map[string]string{}, ReceiptOperations: map[string]string{}, active: map[string]CostPosting{}}}
	if b.versions == nil {
		b.versions = map[string]costVersion{}
		r.costVersions = b.versions
	}
	if err := b.importCosts(legacy, zone, imported); err != nil {
		return empty, err
	}
	for _, e := range imported {
		b.serviceOrigins[e.ID] = r.previous.holder(Target{PartTarget, e.PartID})
		b.legacyServices[e.ID] = true
	}
	// A kept posting must still point to a real cancelled event.
	maps.Copy(b.serviceOrigins, services.origins)
	b.carryPostings(r.previous.Costs)
	if err := r.costActions(j, &b); err != nil {
		return empty, err
	}
	events := map[string]Target{}
	for _, e := range services.Events {
		events[e.ID] = e.Target
	}
	if err := b.applyDecisions(j, r.through, services, events); err != nil {
		return empty, err
	}
	return b.finish(services, events)
}

func (r *careReplay) costActions(j decodedJournal, b *costReplay) error {
	if err := b.costDecisions(j); err != nil {
		return err
	}
	for _, op := range j.recorded {
		if op.Sequence <= r.through && op.Kind == "cost" {
			continue
		}
		if err := b.record(op, j.effects[op.ID]); err != nil {
			return contradiction(fmt.Errorf("cost operation %q: %w", op.ID, err), op.entry())
		}
	}
	for _, op := range j.active {
		if op.Kind == "cost" {
			v := b.versions[op.ID]
			if op.Sequence <= r.through && b.ledger.Aliases[v.posting.ID] != "" {
				continue
			}
			if err := b.apply(op, v); err != nil {
				return contradiction(err, op.entry())
			}
		}
	}
	return nil
}

func (b *costReplay) costDecisions(j decodedJournal) error {
	for _, op := range j.active {
		if c := j.effects[op.ID].Cost; c != nil && c.Decision != nil {
			if err := b.settle(op, *c.Decision); err != nil {
				return contradiction(err, op.entry())
			}
		}
	}
	return nil
}

// A later correction starts with the whole confirmed posting, including
// the other record's evidence and its effective service and payer. An
// empty service after a keep is part of that confirmed state.
func (b *costReplay) carryPostings(prior CostLedger) {
	for id := range prior.Aliases {
		delete(b.postings, id)
	}
	for _, p := range prior.postings {
		if op := prior.Operations[p.ID]; op != "" {
			v := b.versions[op]
			v.posting = p
			b.versions[op] = v
		} else if _, ok := b.postings[p.ID]; ok {
			b.postings[p.ID] = p
		}
	}
}

func (b *costReplay) settle(op Operation, d CostDecision) error {
	s := b.decisions[d.PostingID]
	action := &s.keep
	if d.Action == ReverseCost {
		action = &s.reverse
	}
	if action.ID != "" {
		return fmt.Errorf("conflicting posting decisions")
	}
	*action = op
	if s.keep.ID != "" && s.reverse.ID != "" && (s.keep.Sequence > s.reverse.Sequence || s.keep.RequestID == s.reverse.RequestID) {
		return fmt.Errorf("conflicting posting decisions")
	}
	b.decisions[d.PostingID] = s
	return nil
}

func (b *costReplay) record(op Operation, e Effects) error {
	c := e.Cost
	prev, wasCost := b.versions[op.Supersedes]
	if wasCost && b.ledger.Aliases[prev.posting.ID] != "" {
		return fmt.Errorf("posting already merged")
	}
	if op.Kind != "cost" {
		if !wasCost {
			return nil
		}
		if op.Kind != "cancel" {
			return fmt.Errorf("cost replaced by unrelated action")
		}
		if p := prev.posting; p.ID != "" && (prev.change.Posting.Legacy == nil || e.MergedEdit) {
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
		p, err := b.posting(op, c.Posting, prev, e.MergedEdit)
		if err != nil {
			return err
		}
		v.posting = p
	} else if wasCost && (c.Receipt == nil || prev.change.Receipt == nil || c.Receipt.ID != prev.change.Receipt.ID) {
		return fmt.Errorf("incompatible cost correction")
	}
	b.versions[op.ID] = v
	return nil
}

func (b *costReplay) posting(op Operation, entry *CostEntry, prev costVersion, mergedEdit bool) (CostPosting, error) {
	p := entry.posting(op)
	var original CostPosting
	if prev.change != nil {
		original = prev.posting
		if original.ID == "" || !sameCostSource(entry.Legacy, prev.change.Posting.Legacy) {
			return p, fmt.Errorf("incompatible posting correction")
		}
	} else if entry.Legacy != nil {
		original = b.postings[p.ID]
		if original.ID == "" {
			return p, fmt.Errorf("unrecognized cost source")
		}
	}
	if p.ServiceID != "" && b.legacyServices[p.ServiceID] != (entry.LegacyServiceID != "") {
		return p, fmt.Errorf("incorrect service reference kind")
	}
	if original.ID != "" {
		var err error
		if p, err = b.correctPosting(op, original, p, mergedEdit); err != nil {
			return p, err
		}
	}
	p.SourceIDs = unionIDs(p.SourceIDs, []string{op.ID})
	return p, nil
}

func (b *costReplay) correctPosting(op Operation, original, p CostPosting, mergedEdit bool) (CostPosting, error) {
	settlement := b.decisions[original.ID]
	if reversal := settlement.reverse; mergedEdit && reversal.ID != "" && reversal.Sequence < op.Sequence {
		return p, fmt.Errorf("posting already reversed")
	}
	if kept := settlement.keep; kept.ID != "" && kept.Sequence < op.Sequence && p.ServiceID == "" {
		// Until the first confirmation following a keep we still need
		// the service to validate that decision. Afterwards it is empty.
		p.ServiceID = original.ServiceID
	}
	if original.Kind != p.Kind || original.Target != p.Target || original.ServiceID != p.ServiceID {
		return p, fmt.Errorf("posting changed subject, kind or service")
	}
	if mergedEdit && (original.ChargeReceiptID != p.ChargeReceiptID || original.FundingPostingID != p.FundingPostingID) {
		return p, fmt.Errorf("posting changed receipt or funding")
	}
	p.ID = original.ID
	return CorrectCostPosting(original, p)
}

func sameCostSource(a, b *LegacyReference) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (b *costReplay) apply(op Operation, v costVersion) error {
	c := v.change
	switch {
	case c.Posting != nil:
		p := v.posting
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
	case c.Duplicate != nil:
		b.input.Duplicates = append(b.input.Duplicates, *c.Duplicate)
	}
	return nil
}

func (b *costReplay) entry(p CostPosting) ContradictingEntry {
	return ContradictingEntry{OperationID: b.ledger.Operations[p.ID], Target: p.Target, at: p.At}
}

func (b *costReplay) finish(services ServiceLedger, events map[string]Target) (CostLedger, error) {
	var empty CostLedger
	b.linkReceipts()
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

// A keep was validated and detached before the next merge. The posting
// may now be only evidence for another charge. Keep all decisions for
// conflict checks, but only reversals need to be reapplied to the ledger.
func (b *costReplay) applyDecisions(j decodedJournal, through int64, services ServiceLedger, events map[string]Target) error {
	for id, decision := range b.decisions {
		p := b.postings[id]
		for _, op := range []Operation{decision.keep, decision.reverse} {
			if op.Sequence <= through {
				continue
			}
			// Only the initial, unmarked history may contain an old
			// account decision on an individual item.
			legacy := through == 0 && !j.effects[op.ID].MergedEdit
			if err := op.checkPostingTarget(p, legacy); err != nil {
				return err
			}
		}
		if decision.keep.Sequence > through {
			if p.ServiceID == "" || services.Aliases[p.ServiceID] != "" || events[p.ServiceID].ID != "" || !services.matchesTarget(b.serviceOrigins[p.ServiceID], p.Target) {
				return fmt.Errorf("keep requires a cancelled service")
			}
			p.ServiceID = ""
			b.postings[id] = p
		}
		if decision.reverse.ID != "" {
			b.input.Reversals = append(b.input.Reversals, id)
		}
	}
	return nil
}

func (b *costReplay) linkReceipts() {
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
