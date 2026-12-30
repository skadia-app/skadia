package workshop

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Corrections ties the current ledger entries to the journal versions that
// may change them. Build it before filtering or paging the history.
type Corrections struct {
	p            *Projection
	primary      map[Target]bool
	events       map[string]ServiceEvent
	work         map[workStep]ServiceWork
	points       map[string]ServicePoint
	definitions  map[string]bool
	postings     map[string]CostPosting
	imports      map[LegacyReference]string
	legacyEvents map[string]bool
}

type workStep struct {
	operation, part string
}

func (p Projection) mergePrimaries() map[Target]bool {
	primary := make(map[Target]bool, len(p.Merges))
	for _, t := range p.Merges {
		primary[t] = true
	}
	return primary
}

func (p *Projection) Corrections() Corrections {
	c := Corrections{p: p, primary: p.mergePrimaries(), events: map[string]ServiceEvent{}, points: map[string]ServicePoint{},
		work: map[workStep]ServiceWork{}, definitions: map[string]bool{}, postings: map[string]CostPosting{},
		imports: map[LegacyReference]string{}, legacyEvents: map[string]bool{}}
	for _, event := range p.Services.Events {
		if event.AssemblyWork() {
			c.work[workStep{event.OperationID, event.Target.ID}] = event.ServiceWork
			continue
		}
		c.events[event.OperationID] = event
		if ref := event.Source(); ref != nil {
			c.imports[*ref] = event.OperationID
			c.legacyEvents[event.ID] = true
		}
	}
	for _, task := range p.Services.Tasks {
		c.definitions[task.OperationID] = true
		if ref := task.Source(); ref != nil {
			c.imports[*ref] = task.OperationID
		}
	}
	for _, series := range p.Services.Series {
		c.definitions[series.OperationID] = true
	}
	for _, point := range p.Services.Points {
		c.points[point.OperationID] = point
	}
	for id, posting := range p.Costs.active {
		if version := p.Costs.Operations[id]; version != "" {
			c.postings[version] = posting
		}
	}
	return c
}

func (c Corrections) editable(op Operation) bool {
	if !op.Correctable() {
		return false
	}
	e := c.p.journal.effects[op.ID]
	switch {
	case e.Service != nil:
		return c.events[op.ID].ID != "" || c.points[op.ID].ID != "" || c.definitions[op.ID]
	case e.Cost != nil && e.Cost.Posting != nil:
		return c.postings[op.ID].ID != ""
	}
	return true
}

// A reversal also makes a posting read-only. Only a confirmed alias
// identifies a second record of a shared entry.
func (c Corrections) mergedEvidence(op Operation, e Effects) bool {
	id := c.p.journal.roots.root(op.ID)
	switch {
	case e.Cost != nil && e.Cost.Posting != nil:
		if ref := e.Cost.Posting.Legacy; ref != nil {
			id = ref.JournalID()
		}
		return c.p.Costs.Aliases[id] != ""
	case e.Service != nil:
		if ref := e.Service.Legacy; ref != nil {
			id = ref.serviceID()
		}
		return c.p.Services.Aliases[id] != ""
	}
	return false
}

// History preserves what was entered. The editor starts with the entire
// effective event, including tasks and receipts from the other evidence.
func (c Corrections) History(op Operation) (Operation, error) {
	op.Final = !c.editable(op)
	e := c.p.journal.effects[op.ID]
	current := c.p.current(op.Target)
	if op.Final {
		op.EvidenceOnly = c.primary[current] && c.mergedEvidence(op, e)
		return op, nil
	}
	if op.followsMerge() && c.primary[current] {
		op.EditTarget = &current
	}
	if op.Kind == "share" {
		op.ActiveShareMetrics = c.activeShareMetrics(op, e)
	}
	return c.editData(op, e)
}

func (c Corrections) activeShareMetrics(op Operation, e Effects) []Metric {
	ids := c.p.shareIDs[shareKey{c.p.holder(op.Target), e.Since.UTC()}]
	active := []Metric{}
	for _, metric := range usageMetrics {
		if ids[metric] == op.ID {
			active = append(active, metric)
		}
	}
	return active
}

func (c Corrections) editData(op Operation, e Effects) (Operation, error) {
	switch {
	case op.Kind == "edit":
		// Copied fields can follow a corrected predecessor. Keep the
		// evidence in Data and use the projected value for the comparison.
		item := c.p.IdentityAtOrder(op.Target, op.At, op.Order)
		if item == nil || item == e.Identity {
			return op, nil
		}
		e.Identity = item
	case len(e.Actions) > 0:
		e.Actions = slices.Clone(e.Actions)
		for i, action := range e.Actions {
			if work, ok := c.work[workStep{op.ID, action.PartID}]; ok {
				e.Actions[i].TaskIDs, e.Actions[i].Note = work.TaskIDs, work.Notes
			}
		}
	case e.Service != nil && e.Service.Event != nil:
		event := c.events[op.ID]
		e.Service = &ServiceChange{Event: &event.ServiceWork, Legacy: event.Source()}
	case e.Service != nil && e.Service.Point != nil:
		point := c.points[op.ID]
		e.Service = &ServiceChange{Point: &ReadingValue{SeriesID: point.SeriesID, Value: &point.Value}}
	case e.Cost != nil && e.Cost.Posting != nil:
		p := c.postings[op.ID]
		entry := CostEntry{Kind: p.Kind, State: p.State, Amount: p.Amount, Currency: p.Currency,
			PayerGearID: p.PayerGearID, Storage: p.Storage, FundingPostingID: p.FundingPostingID,
			ChargeReceiptID: p.ChargeReceiptID, ReceiptIDs: p.ReceiptIDs, Legacy: e.Cost.Posting.Legacy}
		if c.legacyEvents[p.ServiceID] {
			entry.LegacyServiceID = p.ServiceID
		} else {
			entry.ServiceID = p.ServiceID
		}
		e.Cost = &CostChange{Posting: &entry}
	case e.OpeningSelection != nil || e.MergedEdit:
		// Selection is server-owned and will be decided afresh on preview.
		e.OpeningSelection = nil
	default:
		return op, nil
	}
	e.MergedEdit = false
	var err error
	op.EditData, err = json.Marshal(e)
	return op, err
}

// Prepare checks new writes against the confirmed projection. Old journals
// may have corrections made before the other evidence became read-only.
func (c Corrections) Prepare(added []Operation) error {
	for i, op := range added {
		if op.Kind != "cost" && op.Kind != "service" && op.Supersedes == "" {
			continue
		}
		e, err := DecodeEffects(op)
		if err != nil {
			return err
		}
		if e.MergedEdit {
			return fmt.Errorf("client supplied a journal marker")
		}
		if err := c.checkCostDecision(op, e.Cost, added[:i]); err != nil {
			return err
		}
		prior, err := c.predecessor(op, e)
		if err != nil {
			return err
		}
		// Editing a billed assembly must retain the service identity even
		// when there was only one record of the work.
		continuedWork := len(e.Actions) > 0 && slices.ContainsFunc(prior.Actions, func(a AssemblyAction) bool {
			return len(a.TaskIDs) > 0
		})
		if continuedWork || mergedCorrection(op, e, prior, c.primary) {
			e.MergedEdit = true
			added[i].Data, err = json.Marshal(e)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (c Corrections) predecessor(op Operation, e Effects) (Effects, error) {
	if s := e.Service; s != nil && s.Legacy != nil && c.p.Legacy != nil {
		version, exists := c.imports[*s.Legacy]
		if !exists {
			return Effects{}, contradiction(fmt.Errorf("unknown imported service"), op.entry())
		}
		if version != op.Supersedes {
			return Effects{}, contradiction(fmt.Errorf("inactive imported service version"), op.entry())
		}
	}
	i, exists := c.p.journal.index[op.Supersedes]
	if !exists {
		return Effects{}, nil // ActiveOperations checks missing or inactive predecessors.
	}
	prior := c.p.journal.recorded[i]
	old := c.p.journal.effects[prior.ID]
	if !op.replacesKind(prior) || !c.editable(prior) || op.Kind == "cancel" && !old.Service.allowsCancel() {
		return Effects{}, contradiction(fmt.Errorf("inactive or incompatible correction"), prior.entry())
	}
	return old, nil
}

// The marker distinguishes a complete edit of the combined event from an
// older edit of just one of its records. Work can affect several parts.
func mergedCorrection(op Operation, e, old Effects, primary map[Target]bool) bool {
	if len(primary) == 0 {
		return false
	}
	// Older account-wide decisions could reverse one contribution before
	// the merge. New ones can only affect an account-wide purchase.
	if op.Target.Kind == "account" && e.Cost != nil && e.Cost.Decision != nil {
		return true
	}
	if primary[op.Target] {
		if old.Service != nil || old.Cost != nil || e.Service != nil && e.Service.Legacy != nil ||
			e.Cost != nil && (e.Cost.Decision != nil || e.Cost.Posting != nil && e.Cost.Posting.Legacy != nil) {
			return true
		}
	}
	for _, action := range old.Actions {
		if primary[Target{PartTarget, action.PartID}] {
			return true
		}
	}
	return false
}

func (op Operation) supportsMergedEdit() bool {
	switch op.Kind {
	case "service", "cost":
		return true
	case "work", "move", "cancel":
		return op.Supersedes != ""
	}
	return false
}
