package workshop

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// All references are checked against the effective request. A correction
// can remove a service and decide the fate of its charge together.
func (p *Projection) replayCare() error {
	var legacy LegacyEvidence
	var at time.Time
	if p.Legacy != nil {
		legacy, at = p.Legacy.Evidence, p.Legacy.At
		legacy.Costs = ApplyLegacyCostDefaults(legacy.Costs, p.Legacy.CostDefaults)
	}
	// Legacy booking dates are calendar dates, not instants: place them in
	// the current workshop zone, so they keep their day after a zone change.
	// Legacy maintenance keeps the zone of the takeover (LegacyServices.Zone).
	zone := cmp.Or(p.Zone, legacy.Services.Zone, "UTC")
	services, err := buildServices(p.journal, legacy.Services, at, zone, p.Assembly.Events, p.transfers)
	if err != nil {
		return err
	}
	if services.zone, err = LoadZone(p.Zone); err != nil {
		return err
	}
	costs, err := buildCosts(p.journal, legacy.Costs, zone, services, legacy.Services.Events...)
	if err != nil {
		return err
	}
	for _, t := range p.transfers {
		services, costs, err = services.applyTransfer(t, costs)
		if err != nil {
			i := slices.IndexFunc(p.Operations, func(op Operation) bool {
				return op.Target == t.Source && (op.Kind == "merge" || op.Kind == "conversion")
			})
			if i < 0 {
				return fmt.Errorf("transfer of %s %q without an entry: %w", t.Source.Kind, t.Source.ID, err)
			}
			return contradiction(err, p.Operations[i].entry())
		}
	}
	billed := map[string]bool{}
	for _, event := range p.Assembly.Events {
		if err = costs.ValidateWork(event.PartID, event.PurchaseGearID, event.FundingPostingID, event.PostingIDs, event.At); err != nil {
			return contradiction(err, entryAt(event.At, event.Order, Target{PartTarget, event.PartID}))
		}
		for _, id := range event.PostingIDs {
			if billed[id] {
				return contradiction(fmt.Errorf("work posting used twice"), entryAt(event.At, event.Order, Target{PartTarget, event.PartID}))
			}
			billed[id] = true
		}
	}
	p.Services, p.Costs = services, costs
	return nil
}

type repeatedCompletion struct {
	taskID     string
	task, work ContradictingEntry
}

type completionKey struct {
	taskID, root string
	target       Target
}

// A repair generates a fresh event ID on each edit. Follow the journal
// operation instead, retaining the part and task selected by that operation.
func (j decodedJournal) completionKey(c repeatedCompletion) completionKey {
	return completionKey{c.taskID, j.roots.root(c.work.OperationID), c.work.Target}
}

// CheckCompletions allows corrections and cancellations of historical repeats,
// but no new work against a completion carried over from an imported interval.
func (p Projection) CheckCompletions(before Projection) error {
	if len(p.Services.repeats) == 0 {
		return nil
	}
	existing := make(map[completionKey]bool, len(before.Services.repeats))
	for _, c := range before.Services.repeats {
		existing[before.journal.completionKey(c)] = true
	}
	for _, c := range p.Services.repeats {
		if !existing[p.journal.completionKey(c)] {
			return contradiction(fmt.Errorf("already completed service task %q", c.taskID), c.work, c.task)
		}
	}
	return nil
}
