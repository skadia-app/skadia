package database

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

const crankGroupIssue = workshop.MountingCrankGroup

func crankBlocked(op workshop.Operation, to time.Time) WorkshopIssue {
	return bikeQuestion(crankGroupIssue, op.At, workshop.DirectSpan{PartID: op.Target.ID, Start: op.At, End: to}, "", "")
}

// crankLabels ties each movement to the final exchange, irrespective of how
// many intermediate placements or journal entries the request contains.
type crankLabels struct {
	groups   []workshop.CrankGroup
	labels   map[int]string
	original map[int]bool
}

func newCrankLabels(p workshop.Projection, requestID string) crankLabels {
	return crankLabels{groups: p.CrankGroups(requestID), labels: map[int]string{}, original: map[int]bool{}}
}

func (l *crankLabels) group(op workshop.Operation, part string) int {
	for i, g := range l.groups {
		if op.At.Equal(g.At) && (op.Kind == "move" && g.Parts[part] || op.Kind == "status" && g.Retired[part]) {
			return i + 1
		}
	}
	return 0
}

func (l *crankLabels) label(op workshop.Operation, part string, ordinal int, marker string) (string, bool) {
	group := l.group(op, part)
	if group == 0 {
		return "", marker == ""
	}
	if l.labels[group] == "" {
		if marker == "" {
			l.original[group] = true
			l.labels[group] = fmt.Sprintf("crank-%d-%d", op.Sequence, ordinal)
		} else {
			l.labels[group] = marker
		}
	}
	label := l.labels[group]
	return label, marker == label || marker == "" && op.Supersedes == "" && l.original[group]
}

func (l *crankLabels) mark(op workshop.Operation, e *workshop.Effects) bool {
	if op.Kind == "status" && e.State == workshop.StatusRetired && op.Target.Kind == workshop.PartTarget {
		var ok bool
		e.CrankExchange, ok = l.label(op, op.Target.ID, 0, e.CrankExchange)
		return ok
	}
	for j := range e.Moves {
		m := &e.Moves[j]
		label, ok := l.label(op, m.PartID, j, m.CrankExchange)
		if !ok {
			return false
		}
		m.CrankExchange = label
	}
	return true
}

func (l *crankLabels) entries(op workshop.Operation) ([]workshop.Operation, error) {
	if op.Kind != "move" && op.Kind != "status" {
		return []workshop.Operation{op}, nil
	}
	e, err := workshop.DecodeEffects(op)
	if err != nil {
		return nil, err
	}
	if !l.mark(op, &e) {
		return nil, nil
	}
	if e.CrankExchange == "" && !slices.ContainsFunc(e.Moves, func(m workshop.Move) bool { return m.CrankExchange != "" }) {
		return []workshop.Operation{op}, nil
	}
	return splitCrankMove(op, e)
}

// Split independently correctable movements before committing their first
// version. Keep the leading operation ID and never copy work to a second entry.
func splitCrankMove(op workshop.Operation, e workshop.Effects) ([]workshop.Operation, error) {
	var keys []string
	byGroup := map[string][]workshop.Move{}
	for _, m := range e.Moves {
		key := m.CrankExchange
		if len(byGroup[key]) == 0 {
			keys = append(keys, key)
		}
		byGroup[key] = append(byGroup[key], m)
	}
	if len(keys) == 0 || op.Supersedes != "" {
		var err error
		op.Data, err = json.Marshal(e)
		return []workshop.Operation{op}, err
	}
	var out []workshop.Operation
	for i, key := range keys {
		next, body := op, e
		body.Moves = byGroup[key]
		if key != "" {
			body.Actions = nil
		}
		if !slices.ContainsFunc(body.Moves, func(m workshop.Move) bool { return m.PartID == op.Target.ID }) {
			next.Target = workshopPart(body.Moves[0].PartID)
			next.ID = uuid.NewSHA1(uuid.MustParse(op.ID), []byte("crank:"+strconv.Itoa(i))).String()
		}
		var err error
		next.Data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
		out = append(out, next)
	}
	if len(e.Actions) > 0 && len(byGroup[""]) == 0 {
		next := op
		next.Kind, next.Target = "work", workshopPart(e.Actions[0].PartID)
		next.ID = uuid.NewSHA1(uuid.MustParse(op.ID), []byte("work")).String()
		e.Moves = nil
		var err error
		next.Data, err = json.Marshal(e)
		if err != nil {
			return nil, err
		}
		out = append(out, next)
	}
	return out, nil
}

// Splitting a journal entry must never cause a transient collision to
// displace an occupant. Ignore only the newly assigned ranks at the instant.
func sameCrankMounts(a, b workshop.Timeline) bool {
	if !slices.Equal(a.Effective, b.Effective) || len(a.Direct) != len(b.Direct) {
		return false
	}
	counts := map[workshop.DirectSpan]int{}
	for _, d := range a.Direct {
		d.StartOrder, d.EndOrder = 0, 0
		counts[d]++
	}
	for _, d := range b.Direct {
		d.StartOrder, d.EndOrder = 0, 0
		if counts[d] == 0 {
			return false
		}
		counts[d]--
	}
	return true
}

func crankCandidates(ops []workshop.Operation) bool {
	for _, op := range ops {
		if op.Kind != "move" && op.Kind != "status" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err == nil && (e.CrankExchange != "" || slices.ContainsFunc(e.Moves, func(m workshop.Move) bool { return workshop.IsBikeArmPosition(m.BikePosition) || m.CrankExchange != "" })) {
			return true
		}
	}
	return false
}

func (s *workshopSnapshot) prepareCrankGroups(r *WorkshopRequest, preview *WorkshopPreview, history []workshop.Operation) ([]workshop.Operation, error) {
	if !crankCandidates(preview.Operations) {
		return history, nil
	}
	p, err := workshop.PreviewAttachments(history)
	if err != nil {
		return nil, s.contradictsHistory(err)
	}
	labels := newCrankLabels(p, r.RequestID)
	var ops []workshop.Operation
	var changes []WorkshopChange
	for i, op := range preview.Operations {
		pieces, err := labels.entries(op)
		if err != nil {
			return nil, err
		}
		if len(pieces) == 0 {
			preview.Issues = append(preview.Issues, crankBlocked(op, time.Time{}))
			return history, nil
		}
		for _, piece := range pieces {
			piece.Sequence = preview.Operations[0].Sequence + int64(len(ops))
			ops = append(ops, piece)
			changes = append(changes, r.Changes[i])
		}
	}
	if len(ops) > MaxWorkshopChanges {
		return nil, invalidWorkshop(WorkshopInvalidTooMany, nil)
	}
	next := s.inventoryHistory(ops)
	if len(ops) != len(preview.Operations) {
		split, err := workshop.PreviewAttachments(next)
		if err != nil || split.Assembly.Blocked() || !sameCrankMounts(p.Timeline, split.Timeline) {
			preview.Issues = append(preview.Issues, crankBlocked(preview.Operations[0], time.Time{}))
			return history, nil
		}
	}
	preview.Operations, r.Changes = ops, changes
	return next, nil
}

// Validate the membership as it was recorded, before a later correction,
// cancellation or merge changed the effective attachments. The archive has
// no client decisions and cannot be trusted to select its own groups.
func validateCrankArchive(history []workshop.Operation) error {
	for start := 0; start < len(history); {
		end := start + 1
		for end < len(history) && history[end].RequestID == history[start].RequestID {
			end++
		}
		ops := history[start:end]
		start = end
		if !crankCandidates(ops) {
			continue
		}
		p, err := workshop.PreviewAttachments(history[:end])
		if err != nil {
			return err
		}
		if err := validateCrankBatch(p, ops); err != nil {
			return err
		}
	}
	return nil
}

func validateCrankBatch(p workshop.Projection, ops []workshop.Operation) error {
	labels := newCrankLabels(p, ops[0].RequestID)
	for _, op := range ops {
		if op.Kind != "move" && op.Kind != "status" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return err
		}
		recorded := p.RecordedCrankExchange(op.ID)
		if !labels.mark(op, &e) || e.CrankExchange != "" && e.CrankExchange != recorded ||
			slices.ContainsFunc(e.Moves, func(m workshop.Move) bool { return m.CrankExchange != recorded }) {
			return invalidWorkshop(WorkshopInvalidHistory, nil)
		}
	}
	seen := map[string]bool{}
	for _, key := range labels.labels {
		if seen[key] {
			return invalidWorkshop(WorkshopInvalidHistory, nil)
		}
		seen[key] = true
	}
	return nil
}
