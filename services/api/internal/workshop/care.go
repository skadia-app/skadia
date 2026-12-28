package workshop

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Each merge compares the state that was confirmed at that point. Carry
// that state into the next part of the journal, so later corrections can
// replace or remove a shared fact without exposing its other evidence.
type careReplay struct {
	through         int64
	previous        Projection
	legacy          bool
	sources         map[LegacyReference]Target
	serviceVersions map[string]serviceVersion
	costVersions    map[string]costVersion
}

// A merge is a request of its own. Conversions keep their existing
// request-wide pairing rules. Read old archives up to the first marked
// edit with their original rule: combine the last versions of both sides.
func (p *Projection) replayCare() error {
	r := careReplay{previous: Projection{Merges: map[Target]Target{}, Redirects: map[string]string{}}}
	remaining := p.transfers
	legacyEnd := p.journal.legacyCareEnd()
	if err := p.validateLegacyCare(legacyEnd); err != nil {
		return err
	}
	for i, op := range p.journal.recorded {
		if i+1 < legacyEnd || (op.Kind != "merge" && i+1 != legacyEnd) {
			continue
		}
		r.legacy = i+1 == legacyEnd
		j, work, err := p.careAt(i + 1)
		if err != nil {
			return err
		}
		count := 0
		for _, t := range remaining {
			if j.transferIndex(t) < 0 {
				break
			}
			count++
		}
		if err := r.advance(j, work, p.Legacy, p.Zone, remaining[:count]); err != nil {
			return err
		}
		remaining = remaining[count:]
	}
	if len(p.journal.recorded) == 0 || r.through < p.journal.recorded[len(p.journal.recorded)-1].Sequence {
		r.legacy = false
		if err := r.advance(p.journal, p.Assembly.Events, p.Legacy, p.Zone, remaining); err != nil {
			return err
		}
	}
	p.Services, p.Costs = r.previous.Services, r.previous.Costs
	return p.validateWorkCosts()
}

// Old primary edits are combined with the source only at the end of the
// legacy prefix. Check references immediately before each merge as well:
// only transfers already confirmed then can authorize a cross-item link.
// Do not carry these snapshots forward as joint edits.
func (p *Projection) validateLegacyCare(end int) error {
	if end == 0 {
		return nil
	}
	for i, t := range p.transfers {
		if !t.merge {
			continue
		}
		at := p.journal.transferIndex(t)
		if at < 0 || at >= end {
			break
		}
		j, work, err := p.careAt(at)
		if err != nil {
			return err
		}
		legacy := careReplay{legacy: true}
		if _, _, err := legacy.ledgers(j, work, p.Legacy, p.Zone, p.transfers[:i]); err != nil {
			return err
		}
	}
	return nil
}

// Before joint edits, a correction on the primary changed only its
// contribution. Preserve the resulting task lists, text and charges when
// replaying such a history. A marked request always starts from the full
// result of all earlier confirmations.
func (j decodedJournal) legacyCareEnd() int {
	primary := map[Target]bool{}
	end := 0
	for i, op := range j.recorded {
		e := j.effects[op.ID]
		if e.MergedEdit {
			break
		}
		if e.Merge != nil {
			primary[e.Merge.transfer(op.Target).Target] = true
		}
		if op.Supersedes != "" && op.Target != j.recorded[j.index[op.Supersedes]].Target && op.Kind != "move" {
			break
		}
		if mergedCorrection(op, e, j.effects[op.Supersedes], primary) {
			end = i + 1
		}
	}
	// Include the rest of the same atomic request, e.g. its balancing share.
	for end > 0 && end < len(j.recorded) && j.recorded[end].RequestID == j.recorded[end-1].RequestID && !j.effects[j.recorded[end].ID].MergedEdit {
		end++
	}
	return end
}

func (j decodedJournal) transferIndex(t identityTransfer) int {
	return slices.IndexFunc(j.recorded, func(op Operation) bool {
		return op.Target == t.Source && (op.Kind == "merge" || op.Kind == "conversion" && j.effects[op.ID].Conversion.Action != "keep")
	})
}

func (p *Projection) careAt(end int) (decodedJournal, []AssemblyEvent, error) {
	j := p.journal
	if end == len(j.recorded) {
		return j, p.Assembly.Events, nil
	}
	j.recorded = j.recorded[:end]
	var err error
	if j.active, err = ActiveOperations(j.recorded); err != nil {
		return j, nil, err
	}
	j.orderImports(p.Legacy)
	return j, workAtConfirmation(j), nil
}

func (r *careReplay) ledgers(j decodedJournal, work []AssemblyEvent, takeover *Takeover, zone string, transfers []identityTransfer) (ServiceLedger, CostLedger, error) {
	var legacy LegacyEvidence
	var at time.Time
	if takeover != nil {
		legacy, at = takeover.Evidence, takeover.At
		legacy.Costs = ApplyLegacyCostDefaults(legacy.Costs, takeover.CostDefaults)
	}
	// The reporting zone dates legacy bookings. Imported maintenance
	// retains the zone in which its deadlines were recorded.
	zone = cmp.Or(zone, legacy.Services.Zone, "UTC")
	services, err := r.buildServices(j, legacy.Services, at, zone, work, transfers)
	if err != nil {
		return services, CostLedger{}, err
	}
	if services.zone, err = LoadZone(zone); err != nil {
		return services, CostLedger{}, err
	}
	costs, err := r.buildCosts(j, legacy.Costs, zone, services, legacy.Services.Events...)
	return services, costs, err
}

func (r *careReplay) advance(j decodedJournal, work []AssemblyEvent, takeover *Takeover, zone string, transfers []identityTransfer) error {
	services, costs, err := r.ledgers(j, work, takeover, zone, transfers)
	if err != nil {
		return err
	}
	for _, t := range transfers {
		i := j.transferIndex(t)
		if i < 0 {
			return fmt.Errorf("transfer of %s %q without an entry", t.Source.Kind, t.Source.ID)
		}
		services, costs, err = services.applyTransfer(t, costs)
		if err != nil {
			return contradiction(err, j.recorded[i].entry())
		}
		if t.merge {
			r.previous.Merges[t.Source] = t.Target
		} else {
			r.previous.Redirects[t.Source.ID] = t.Target.ID
		}
	}
	if len(j.recorded) > 0 {
		r.through = j.recorded[len(j.recorded)-1].Sequence
	}
	r.previous.Services, r.previous.Costs = services, costs
	return nil
}

func (p *Projection) validateWorkCosts() error {
	billed := map[string]bool{}
	for _, event := range p.Assembly.Events {
		if err := p.Costs.ValidateWork(event.PartID, event.PurchaseGearID, event.FundingPostingID, event.PostingIDs, event.At); err != nil {
			return contradiction(err, entryAt(event.At, event.Order, Target{PartTarget, event.PartID}))
		}
		for _, id := range event.PostingIDs {
			if billed[id] {
				return contradiction(fmt.Errorf("work posting used twice"), entryAt(event.At, event.Order, Target{PartTarget, event.PartID}))
			}
			billed[id] = true
		}
	}
	return nil
}

type repeatedCompletion struct {
	taskID, eventID string
	task, work      ContradictingEntry
}

type completionKey struct {
	taskID, eventID string
}

// Compare both histories under the confirmed pairing. For assembly work
// only the operation changes on correction, while the part stays distinct.
func (p Projection) completionKey(c repeatedCompletion) completionKey {
	id := cmp.Or(p.Services.Aliases[c.eventID], c.eventID)
	if op, part, assembly := strings.Cut(id, ":"); assembly {
		id = p.journal.roots.root(op) + ":" + part
	}
	return completionKey{c.taskID, id}
}

// CheckCompletions allows corrections and cancellations of historical repeats,
// but no new work against a completion carried over from an imported interval.
func (p Projection) CheckCompletions(before Projection) error {
	if len(p.Services.repeats) == 0 {
		return nil
	}
	existing := make(map[completionKey]bool, len(before.Services.repeats))
	for _, c := range before.Services.repeats {
		existing[p.completionKey(c)] = true
	}
	for _, c := range p.Services.repeats {
		if !existing[p.completionKey(c)] {
			return contradiction(fmt.Errorf("already completed service task %q", c.taskID), c.work, c.task)
		}
	}
	return nil
}

// The inventory replay contains only today's work. A merge can refer to an
// earlier version of a step that has since been replaced or cancelled.
func workAtConfirmation(j decodedJournal) []AssemblyEvent {
	var work []AssemblyEvent
	for _, op := range j.active {
		if op.Kind != "move" && op.Kind != "work" {
			continue
		}
		for _, a := range j.effects[op.ID].Actions {
			if len(a.TaskIDs) > 0 {
				work = append(work, AssemblyEvent{AssemblyAction: a, ChangeID: op.ID, At: op.At, Order: op.Order})
			}
		}
	}
	return work
}
