package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A decision only changes the movement that raised it. Replaying the same
// request under the account lock must rediscover every question and answer.
type bikePlan struct {
	registry      catalog.Registry
	before, after workshop.Projection
	ops           []workshop.Operation
	effects       []workshop.Effects
	answers       map[string]string
	asked         map[string]bool
	issues        []WorkshopIssue
	invalid       bool
	changed       bool
}

func (b *bikePlan) ask(issue WorkshopIssue) string {
	if b.asked[issue.Key] {
		return ""
	}
	b.asked[issue.Key] = true
	if answer, ok := b.answers[issue.Key]; ok {
		if !slices.Contains(issue.Choices, answer) {
			b.invalid = true
			return ""
		}
		delete(b.answers, issue.Key)
		return answer
	}
	b.issues = append(b.issues, issue)
	return ""
}

func bikeQuestion(code string, at time.Time, d workshop.DirectSpan, other, next string, choices ...string) WorkshopIssue {
	params := map[string]any{"start": at, "position": d.BikePosition, "parentId": d.ParentID, "gearId": d.GearID, "other": other, "nextParentId": next}
	if !d.End.IsZero() {
		params["end"] = d.End
	}
	return WorkshopIssue{
		Key:  fmt.Sprintf("bike:%s:%s:%s:%s:%s:%s:%s:%s:%s", code, at.Format(time.RFC3339Nano), d.PartID, d.Start.Format(time.RFC3339Nano), d.ParentID, d.GearID, d.BikePosition, other, next) + ":" + d.Slot,
		Code: code, Target: workshopPart(d.PartID), Severity: WorkshopBlocking, Scope: WorkshopIssueChange, Parameters: params, Choices: choices,
	}
}

func bikeMoveAt(d workshop.DirectSpan) workshop.Move {
	return workshop.Move{PartID: d.PartID, GearID: d.GearID, ParentID: d.ParentID, Slot: d.Slot, BikePosition: d.BikePosition, PositionReason: d.PositionReason}
}

func sameBikePlace(m workshop.Move, d workshop.DirectSpan) bool {
	return m.PartID == d.PartID && m.ParentID == d.ParentID && m.GearID == d.GearID && m.Slot == d.Slot
}

func bikeSpan(m workshop.Move, at time.Time) workshop.DirectSpan {
	return workshop.DirectSpan{PartID: m.PartID, GearID: m.GearID, ParentID: m.ParentID, Slot: m.Slot, BikePosition: m.BikePosition, Start: at, PositionReason: m.PositionReason}
}

func (b *bikePlan) prior(op workshop.Operation, m workshop.Move) (workshop.DirectSpan, bool) {
	for _, d := range b.before.Timeline.Direct {
		if sameBikePlace(m, d) && d.Window().Contains(op.At) {
			return d, true
		}
	}
	return workshop.DirectSpan{}, false
}

// Only the same attachment can keep an unsupported place on correction.
// A new installation after a removal must be checked against today's rules.
func (b *bikePlan) corrected(op workshop.Operation, m workshop.Move) (workshop.Move, bool) {
	for _, was := range b.before.RecordedMoves(op.Supersedes) {
		if sameBikePlace(m, bikeSpan(was, op.At)) {
			return was, true
		}
	}
	return workshop.Move{}, false
}

// A takeover has no operation to supersede. Only a dated correction
// naming the original direct span can retain its unsupported location.
func (b *bikePlan) retimed(r *WorkshopRequest, op workshop.Operation, m workshop.Move) bool {
	for _, a := range r.mountings {
		if a.PartID != m.PartID || !a.From.Equal(op.At) || a.Start.IsZero() || a.PositionReason != "" || a.BikePosition != "" {
			continue
		}
		for _, d := range b.before.Timeline.Direct {
			if sameBikePlace(m, d) && d.Start.Equal(a.Start) && d.BikePosition == "" && d.GearID == a.GearID && d.ParentID == a.ParentID && d.Slot == a.Slot {
				return true
			}
		}
	}
	return false
}

func (b *bikePlan) normalize(i int, m *workshop.Move, r *WorkshopRequest) {
	op := b.ops[i]
	planned := r.Changes[i].planned
	at := op.At
	part := b.after.DefinitionAt(workshopPart(m.PartID), at)
	family := workshop.BikePart(b.registry, part)
	invalid := func() { b.ask(bikeQuestion("bikePlace", at, bikeSpan(*m, at), "", "")) }
	old, corrected := b.corrected(op, *m)
	m.CrankStorage = false
	if family == workshop.BikeRemote {
		b.snapshotRemote(op, m)
	}
	if !b.sameClarifiedMount(op, *m) {
		invalid()
		return
	}
	if corrected && old.BikePosition == m.BikePosition && (m.PositionReason == "" || m.PositionReason == old.PositionReason) {
		m.PositionReason, m.CorrectSide, m.CrankStorage = old.PositionReason, old.CorrectSide, old.CrankStorage
		return
	}
	if planned && m.PositionReason == "" && m.BikePosition == "" && b.retimed(r, op, *m) {
		return
	}
	if m.CorrectSide && !planned {
		b.invalid = true
		return
	}
	if m.GearID == "" && m.ParentID == "" {
		parent := b.after.Lifecycle.AtOrder(workshopPart(m.PartID), at, op.Order-1).ParentID
		if !b.normalizeRemoval(m, part, parent, at, planned) {
			invalid()
		}
		return
	}
	if family == "" {
		if m.BikePosition != "" || m.PositionReason != "" {
			invalid()
		}
		return
	}
	if !b.normalizeAttachment(op, m, part, family) {
		invalid()
	}
}

func (b *bikePlan) normalizeRemoval(m *workshop.Move, part workshop.AssemblyDefinition, parent string, at time.Time, planned bool) bool {
	if m.BikePosition != "" {
		return false
	}
	m.CrankStorage = b.crankRemoval(part, parent, at)
	if m.CrankStorage || workshop.BikePart(b.registry, part) != "" {
		m.PositionReason = "storage"
		return true
	}
	return m.PositionReason == "" || planned && m.PositionReason == "storage"
}

func (b *bikePlan) normalizeAttachment(op workshop.Operation, m *workshop.Move, part workshop.AssemblyDefinition, family string) bool {
	at := op.At
	if m.PositionReason == "precision" || m.PositionReason == "pair" {
		prior, same := b.prior(op, *m)
		old, corrected := b.corrected(op, *m)
		return family == workshop.BikeShifter && workshop.BikeSide(m.BikePosition) != "" &&
			(same && prior.BikePosition == "" || corrected && (old.BikePosition == "" || old.PositionReason == m.PositionReason))
	}
	if m.PositionReason != "" && m.PositionReason != "mount" && m.PositionReason != "transfer" {
		return false
	}
	parent := b.after.DefinitionAt(directParent(bikeSpan(*m, at)), at)
	pos, ok := workshop.BikePlace(b.registry, parent, part, m.Slot, m.BikePosition)
	if !ok {
		return false
	}
	m.BikePosition, m.PositionReason = pos, "mount"
	for _, was := range b.before.Timeline.Direct {
		if was.PartID == m.PartID && was.Window().Contains(at) && (was.ParentID != m.ParentID || was.GearID != m.GearID) {
			m.PositionReason = "transfer"
			break
		}
	}
	return true
}

func (b *bikePlan) encode(history []workshop.Operation) error {
	for i, e := range b.effects {
		if len(e.Moves) == 0 {
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		b.ops[i].Data = data
	}
	b.updateHistory(history)
	return nil
}

// Only request operations may be extended. Never change a later entry
// automatically when a backdated move brings an occupant into its way.
func (b *bikePlan) at(at time.Time, part string) (int, int) {
	index := -1
	for i, e := range b.effects {
		if len(e.Moves) == 0 || !b.ops[i].At.Equal(at) {
			continue
		}
		index = i
		for j, m := range e.Moves {
			if m.PartID == part {
				return i, j
			}
		}
	}
	return index, -1
}

func (b *bikePlan) snapshotRemote(op workshop.Operation, m *workshop.Move) {
	if m.RemoteFunctions != nil || m.ParentID == "" && m.GearID == "" {
		return
	}
	b.changed = true
	m.RemoteFunctions = b.after.IdentityAtOrder(workshopPart(m.PartID), op.At, op.Order).RemoteSelection()
}

func (b *bikePlan) write(i int, m workshop.Move) {
	if workshop.IsBikeRemotePosition(m.BikePosition) {
		b.snapshotRemote(b.ops[i], &m)
	}
	b.changed = true
	e := &b.effects[i]
	for j, v := range e.Moves {
		if v.PartID == m.PartID {
			e.Moves[j] = m
			return
		}
	}
	e.Moves = append(e.Moves, m)
}

func (s *workshopSnapshot) prepareBikeMoves(r *WorkshopRequest, preview *WorkshopPreview, history []workshop.Operation) error {
	if !slices.ContainsFunc(preview.Operations, func(o workshop.Operation) bool {
		return o.Kind == "move" || o.Kind == "status" && o.Target.Kind == workshop.PartTarget
	}) {
		return nil
	}
	b := bikePlan{registry: s.catalog.WorkshopCatalog(), before: s.projection, ops: preview.Operations, asked: map[string]bool{}, answers: map[string]string{}}
	r.Decisions = maps.Clone(r.Decisions)
	for k, v := range r.Decisions {
		if strings.HasPrefix(k, "bike:") {
			b.answers[k] = v
			delete(r.Decisions, k)
		}
	}
	if err := b.prepare(r, history); err != nil {
		if _, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
			return err
		}
		return s.contradictsHistory(err)
	}
	if b.invalid || len(b.answers) > 0 {
		return invalidWorkshop(WorkshopInvalidDecision, nil)
	}
	preview.Issues = append(preview.Issues, b.issues...)
	return nil
}

func (b *bikePlan) prepare(r *WorkshopRequest, history []workshop.Operation) error {
	if err := b.decodeMoves(history); err != nil {
		return err
	}
	provisional, err := workshop.PreviewAttachments(history)
	if err != nil {
		return err
	}
	b.after = provisional
	applyEffectiveOrder(b.ops, provisional)
	b.normalizeMoves(r)
	// Settle the carrier before asking about its occupants. Each stage
	// sees every accepted move of the preceding one, including displacements.
	if err := b.swaps(history); err != nil {
		return err
	}
	if err := b.settleBikeMoves(history); err != nil || b.invalid || len(b.issues) > 0 {
		return err
	}
	if !slices.ContainsFunc(b.after.Timeline.Direct, func(d workshop.DirectSpan) bool {
		return workshop.IsBikeArmPosition(d.BikePosition)
	}) {
		return b.retiredCranks()
	}
	for _, stage := range []func(time.Time, []bikeStep){b.cranksetsAt, b.crankMetersAt} {
		if err := b.eachMoveInstant(history, stage); err != nil {
			return err
		}
		if err := b.settleBikeMoves(history); err != nil || b.invalid || len(b.issues) > 0 {
			return err
		}
	}
	return b.retiredCranks()
}

func (b *bikePlan) settleBikeMoves(history []workshop.Operation) error {
	for {
		if !b.changed && (len(b.issues) > 0 || !b.resolveConflicts() && !b.correctSides()) {
			return nil
		}
		if b.invalid || len(b.issues) > 0 {
			return b.encode(history)
		}
		if err := b.refresh(history); err != nil {
			return err
		}
	}
}

// Carry corrected selections before projecting the request. A later
// installation in the same request already depends on the corrected value.
func (b *bikePlan) decodeMoves(history []workshop.Operation) error {
	carried := false
	b.effects = make([]workshop.Effects, len(b.ops))
	for i, op := range b.ops {
		if op.Kind != "move" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return err
		}
		// A corrected removal can become an installation. Discard its old
		// storage marker before even the provisional replay.
		for j, m := range e.Moves {
			if m.CrankStorage && (m.ParentID != "" || m.GearID != "") {
				e.Moves[j].CrankStorage = false
				carried = true
			}
		}
		b.effects[i] = e
		if op.Supersedes != "" && carryRemoteSelections(e.Moves, b.before.RecordedMoves(op.Supersedes)) {
			carried = true
		}
	}
	if carried {
		return b.encode(history)
	}
	return nil
}

func carryRemoteSelections(moves, previous []workshop.Move) bool {
	carried := false
	for i, m := range moves {
		if m.RemoteFunctions != nil || m.ParentID == "" && m.GearID == "" {
			continue
		}
		for _, was := range previous {
			if was.PartID == m.PartID && was.RemoteFunctions != nil {
				moves[i].RemoteFunctions = was.RemoteFunctions
				carried = true
				break
			}
		}
	}
	return carried
}

func (b *bikePlan) normalizeMoves(r *WorkshopRequest) {
	for i, e := range b.effects {
		for j := range e.Moves {
			was := e.Moves[j]
			b.normalize(i, &e.Moves[j], r)
			now := e.Moves[j]
			b.changed = b.changed || now.CrankStorage != was.CrankStorage || now.BikePosition != was.BikePosition || now.PositionReason != was.PositionReason || now.CorrectSide != was.CorrectSide
		}
	}
}

func (b *bikePlan) refresh(history []workshop.Operation) error {
	if err := b.encode(history); err != nil {
		return err
	}
	var err error
	b.after, err = workshop.PreviewAttachments(history)
	b.changed = false
	return err
}

// Conversions are planned later, after the inventory is known.
func (b *bikePlan) updateHistory(history []workshop.Operation) {
	i := len(history)
	for _, op := range slices.Backward(b.ops) {
		if op.Kind != "conversion" {
			i--
			history[i] = op
		}
	}
}

// A dated side entry may move within its recorded installation, never
// across a removal and reinstallation at the same local slot.
func (b *bikePlan) sameClarifiedMount(op workshop.Operation, m workshop.Move) bool {
	var old workshop.Move
	for _, v := range b.before.RecordedMoves(op.Supersedes) {
		if v.PartID == m.PartID {
			old = v
			break
		}
	}
	if old.PositionReason != "precision" && old.PositionReason != "pair" {
		return true
	}
	if !sameBikePlace(m, bikeSpan(old, op.At)) {
		return false
	}
	original, found := b.priorChange(op.Supersedes)
	if !found {
		return false
	}
	was, ok := b.prior(original, old)
	now, exists := b.prior(op, old)
	return ok && exists && was.MountedSince().Equal(now.MountedSince())
}

func (b *bikePlan) priorChange(id string) (workshop.Operation, bool) {
	for _, o := range b.before.Operations {
		if o.ID == id {
			return o, true
		}
	}
	return workshop.Operation{}, false
}
