package database

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A client may echo the recorded label or omit it. Only the server selects
// the members, using active entries of the account's unfiltered journal.
type crankCorrection struct {
	at      time.Time
	cancel  bool
	before  string
	anchor  *workshop.ActivityAnchor
	reasons map[string]string
}

func (c crankCorrection) same(other crankCorrection) bool {
	if c.cancel || other.cancel {
		return c.cancel == other.cancel
	}
	return c.at.Equal(other.at) && c.before == other.before && (c.anchor == other.anchor || c.anchor != nil && other.anchor != nil && *c.anchor == *other.anchor)
}

func (s *workshopSnapshot) expandCrankCorrections(r WorkshopRequest) (WorkshopRequest, *WorkshopIssue, error) {
	p := s.projection
	entries, groups := crankEntries(p, r.Changes)
	if len(entries) == 0 {
		return r, nil, nil
	}
	// Validate the full request first. Times are shared within a group,
	// but each explicitly edited member keeps its own reason.
	pending := make([]string, len(r.Changes))
	seen := map[string]crankCorrection{}
	for i, c := range r.Changes {
		if i > 0 && c.Order <= r.Changes[i-1].Order {
			return r, nil, invalidWorkshop(WorkshopInvalidTime, nil)
		}
		op, edit, valid, err := s.crankInstruction(c, entries)
		if err != nil {
			return r, nil, err
		}
		if op.ID == "" {
			continue
		}
		key := p.RecordedCrankExchange(op.ID)
		prev, already := seen[key]
		if !valid || already && !prev.same(edit) {
			issue := crankBlocked(op, edit.at)
			return r, &issue, nil
		}
		pending[i] = key
		if already {
			maps.Copy(prev.reasons, edit.reasons)
			continue
		}
		seen[key] = edit
	}
	return s.applyCrankCorrections(r, pending, seen, groups)
}

func (s *workshopSnapshot) applyCrankCorrections(r WorkshopRequest, pending []string, seen map[string]crankCorrection, groups map[string][]workshop.Operation) (WorkshopRequest, *WorkshopIssue, error) {
	var changes []WorkshopChange
	for i, c := range r.Changes {
		key := pending[i]
		if key == "" {
			changes = append(changes, c)
			continue
		}
		if _, done := seen[key]; !done {
			continue
		}
		items, issue, err := s.crankChanges(groups[key], seen[key])
		delete(seen, key)
		if err != nil || issue != nil {
			return r, issue, err
		}
		changes = append(changes, items...)
	}
	r, err := r.withPlannedChanges(changes)
	return r, nil, err
}

func crankEntries(p workshop.Projection, changes []WorkshopChange) (map[string]workshop.Operation, map[string][]workshop.Operation) {
	if !slices.ContainsFunc(changes, func(c WorkshopChange) bool {
		return c.Kind == workshopMounting || p.RecordedCrankExchange(c.Supersedes) != ""
	}) {
		return nil, nil
	}
	entries := map[string]workshop.Operation{}
	groups := map[string][]workshop.Operation{}
	for _, op := range p.Operations {
		if key := p.RecordedCrankExchange(op.ID); key != "" {
			entries[op.ID] = op
			groups[key] = append(groups[key], op)
		}
	}
	return entries, groups
}

func (s *workshopSnapshot) crankInstruction(c WorkshopChange, entries map[string]workshop.Operation) (workshop.Operation, crankCorrection, bool, error) {
	op := entries[c.Supersedes]
	edit := crankCorrection{at: c.At.UTC(), cancel: c.Kind == "cancel", before: c.BeforeID, reasons: map[string]string{}}
	valid := true
	if c.Kind == workshopMounting {
		m, err := s.statedMounting(c)
		if err != nil {
			return op, edit, false, err
		}
		op, edit.at, valid = s.projection.CrankBoundary(m)
	} else if op.ID != "" {
		var err error
		edit.anchor, valid, err = s.crankEdit(op, c, edit.reasons)
		if err != nil {
			return op, edit, false, err
		}
	}
	return op, edit, valid, nil
}

func (s *workshopSnapshot) crankChanges(members []workshop.Operation, edit crankCorrection) ([]WorkshopChange, *WorkshopIssue, error) {
	var changes []WorkshopChange
	for _, member := range members {
		item, err := s.crankChange(member, edit)
		if err != nil {
			return nil, nil, err
		}
		if !edit.cancel {
			if conflict := s.crossedCrankMove(member, edit); conflict != nil {
				return nil, conflict, nil
			}
		}
		changes = append(changes, item)
	}
	return changes, nil, nil
}

func (s *workshopSnapshot) crankEdit(op workshop.Operation, c WorkshopChange, reasons map[string]string) (*workshop.ActivityAnchor, bool, error) {
	current := cmp.Or(s.projection.Merges[op.Target], op.Target)
	if c.Ref != "" || c.Target.LocalRef != "" || c.Target.Kind != op.Target.Kind || c.Target.ID != op.Target.ID && c.Target.ID != current.ID ||
		c.Kind != op.Kind && c.Kind != "cancel" {
		return nil, false, nil
	}
	input := op
	input.Data, input.Kind, input.Supersedes = c.Data, c.Kind, op.ID
	next, err := workshop.DecodeEffects(input)
	if err != nil {
		return nil, false, nil
	}
	if c.Kind == "cancel" {
		return nil, c.BeforeID == "", nil
	}
	old, err := workshop.DecodeEffects(op)
	if err != nil {
		return nil, false, err
	}
	if next.State != old.State || next.CrankExchange != "" && next.CrankExchange != old.CrankExchange ||
		len(next.Actions) > 0 || len(next.Moves) != len(old.Moves) {
		return nil, false, nil
	}
	reasons[op.ID] = next.Reason
	return next.Anchor, sameCrankMoves(old, next, op.At), nil
}

func sameCrankMoves(old, next workshop.Effects, at time.Time) bool {
	for j, m := range next.Moves {
		was := old.Moves[j]
		if !sameBikePlace(m, bikeSpan(was, at)) || m.BikePosition != "" && m.BikePosition != was.BikePosition ||
			m.PositionReason != "" && m.PositionReason != was.PositionReason || m.CorrectSide && !was.CorrectSide ||
			m.CrankExchange != "" && m.CrankExchange != was.CrankExchange || len(m.Positions) > 0 || m.RemoteFunctions != nil {
			return false
		}
	}
	return true
}

func (s *workshopSnapshot) crankChange(op workshop.Operation, edit crankCorrection) (WorkshopChange, error) {
	current := cmp.Or(s.projection.Merges[op.Target], op.Target)
	change := WorkshopChange{Kind: op.Kind, At: edit.at, Target: WorkshopRef{Kind: current.Kind, ID: current.ID}, Supersedes: op.ID, BeforeID: edit.before, crankCorrection: true}
	if edit.cancel {
		change.Kind, change.Data = "cancel", json.RawMessage(`{}`)
		return change, nil
	}
	e, err := workshop.DecodeEffects(op)
	if err != nil {
		return change, err
	}
	e.Anchor = edit.anchor
	if reason, ok := edit.reasons[op.ID]; ok {
		e.Reason = reason
	}
	for i := range e.Moves {
		m := &e.Moves[i]
		m.PartID = cmp.Or(s.projection.Merges[workshopPart(m.PartID)].ID, m.PartID)
		m.ParentID = cmp.Or(s.projection.Merges[workshopPart(m.ParentID)].ID, m.ParentID)
		m.GearID = cmp.Or(s.projection.Merges[workshopGear(m.GearID)].ID, m.GearID)
	}
	change.Data, err = json.Marshal(e)
	return change, err
}

func (edit crankCorrection) anchorOrder(p workshop.Projection) int64 {
	if edit.before != "" {
		for _, op := range p.Operations {
			if op.ID == edit.before {
				return op.Order
			}
		}
	}
	return 0
}

// Replay can silently accept a transfer after the meter has already moved
// elsewhere. Such a correction would reverse the order of two real moves.
func (s *workshopSnapshot) crossedCrankMove(op workshop.Operation, edit crankCorrection) *WorkshopIssue {
	p, to := s.projection, edit.at
	if op.At.Equal(to) && edit.before == "" {
		return nil
	}
	anchor := edit.anchorOrder(p)
	for _, m := range p.RecordedMoves(op.ID) {
		id := cmp.Or(p.Merges[workshopPart(m.PartID)].ID, m.PartID)
		for _, c := range p.Changes {
			if !crossesCrankBoundary(p, op, c, to, anchor) {
				continue
			}
			if slices.ContainsFunc(c.Moves, func(other workshop.Move) bool { return other.PartID == id }) {
				issue := crankBlocked(op, to)
				issue.Target = workshopPart(id)
				issue.Parameters["operationId"] = c.ID
				issue.Parameters["at"] = c.At
				return &issue
			}
		}
	}
	return nil
}

// A separate entry can follow the exchange at the same timestamp. Moving
// past it also changes the basis of that entry. Group members move together.
func crossesCrankBoundary(p workshop.Projection, op workshop.Operation, c workshop.Change, to time.Time, anchor int64) bool {
	if p.RecordedCrankExchange(c.ID) == p.RecordedCrankExchange(op.ID) {
		return false
	}
	rank := cmp.Or(c.At.Compare(op.At), cmp.Compare(c.Order, op.Order))
	if anchor != 0 && c.At.Equal(to) {
		// Inserting before the anchor leaves it and later entries after the exchange.
		return (rank < 0) != (c.Order < anchor)
	}
	if to.After(op.At) {
		return rank > 0 && !c.At.After(to)
	}
	return rank < 0 && !c.At.Before(to)
}
