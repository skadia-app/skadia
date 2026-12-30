package workshop

import (
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

const (
	remoteFunctions = "bike.remote_functions"
	shifterSide     = "position.left_right"
	shifterQuantity = "quantity"
)

type bikeFields struct {
	side, quantity, functions bool
}

type bikeValues struct {
	side        string
	quantity    float64
	hasQuantity bool
	functions   []any
	fromMove    bikeFields
}

// RemoteSelection returns an explicit selection even for a part whose
// functions have never been entered. The next mount fixes this boundary.
func (i *Identity) RemoteSelection() []any {
	if i != nil {
		if values, ok := i.Attributes[remoteFunctions].([]any); ok {
			return slices.Clone(values)
		}
	}
	return []any{}
}

func bikeSnapshot(i *Identity) bikeValues {
	if i == nil {
		return bikeValues{}
	}
	q, ok := i.Definition.Numbers[shifterQuantity]
	return bikeValues{side: i.Definition.Options[shifterSide], quantity: q, hasQuantity: ok, functions: i.RemoteSelection()}
}

func bikeMoveValues(m Move) bikeValues {
	if m.RemoteFunctions != nil {
		return bikeValues{functions: m.RemoteFunctions, fromMove: bikeFields{functions: true}}
	}
	pair := m.PositionReason == "pair"
	if !pair && !m.CorrectSide {
		return bikeValues{}
	}
	side := PartSide(m.BikePosition)
	return bikeValues{side: side, quantity: 1, hasQuantity: pair, fromMove: bikeFields{side: side != "", quantity: pair}}
}

// A movement may state new details for the part itself. Never write those
// details into the declaration, the takeover or the recorded edit.
func moveIdentity(previous *Identity, m Move) *Identity {
	v := bikeMoveValues(m)
	if previous == nil || !v.fromMove.functions && (!v.fromMove.side || BikePart(sharedCatalog(), previous.Definition) != BikePositionFamily(m.BikePosition)) {
		return nil
	}
	return v.fromMove.apply(previous, v)
}

func (f bikeFields) inherit(item, previous *Identity) *Identity {
	if previous == nil {
		return item
	}
	family := BikePart(sharedCatalog(), item.Definition)
	if family != BikePart(sharedCatalog(), previous.Definition) {
		return item
	}
	switch family {
	case BikeRemote:
		f = bikeFields{functions: f.functions}
	case BikeArm:
		f = bikeFields{side: f.side}
	case BikeShifter:
		f.functions = false
	default:
		return item
	}
	if f == (bikeFields{}) {
		return item
	}
	return f.apply(item, bikeSnapshot(previous))
}

// Copy just the maps whose keys change, retaining the catalog descriptions
// of existing fields. Built-in fields may be absent from older data.
func (f bikeFields) apply(item *Identity, values bikeValues) *Identity {
	i := *item
	set := func(key string, value any) {
		i.Attributes = withBikeValue(i.Attributes, key, value, value != nil)
		_, recorded := i.Fields[key]
		if value == nil && recorded {
			i.Fields = withBikeValue(i.Fields, key, gear.Attribute{}, false)
		} else if value != nil && !recorded {
			field, _ := gear.LookupAttribute(key)
			i.Fields = withBikeValue(i.Fields, key, field, true)
		}
	}
	if f.functions {
		set(remoteFunctions, slices.Clone(values.functions))
		if _, ok := i.OptionSets[remoteFunctions]; !ok {
			options, _ := gear.LookupOptionSet(remoteFunctions)
			i.OptionSets = withBikeValue(i.OptionSets, remoteFunctions, options, true)
		}
	}
	if f.side {
		side := values.side
		i.Definition.Options = withBikeValue(i.Definition.Options, shifterSide, side, side != "")
		if side == "" {
			set(shifterSide, nil)
		} else {
			set(shifterSide, side)
			if _, ok := i.OptionSets[shifterSide]; !ok {
				options, _ := gear.LookupOptionSet(shifterSide)
				i.OptionSets = withBikeValue(i.OptionSets, shifterSide, options, true)
			}
		}
	}
	if f.quantity {
		quantity, hasQuantity := values.quantity, values.hasQuantity
		i.Definition.Numbers = withBikeValue(i.Definition.Numbers, shifterQuantity, quantity, hasQuantity)
		if hasQuantity {
			set(shifterQuantity, quantity)
		} else {
			set(shifterQuantity, nil)
		}
	}
	return &i
}

func withBikeValue[V any](values map[string]V, key string, value V, present bool) map[string]V {
	out := maps.Clone(values)
	if !present {
		delete(out, key)
		return out
	}
	if out == nil {
		out = make(map[string]V)
	}
	out[key] = value
	return out
}

// Include replaced moves because a later edit may have copied their values.
func (p Projection) bikeIdentityMoves() (map[Target]*bikeHistory, map[string][]Move) {
	histories := map[Target]*bikeHistory{}
	moves := map[string][]Move{}
	for t, item := range p.Identities {
		if BikePart(sharedCatalog(), item.Definition) == BikeRemote {
			histories[t] = &bikeHistory{initial: bikeSnapshot(item)}
		}
	}
	for _, op := range p.journal.recorded {
		if op.Kind != "move" {
			continue
		}
		for _, m := range p.bikeEffects(op).Moves {
			if bikeMoveValues(m).fromMove != (bikeFields{}) {
				t := Target{PartTarget, m.PartID}
				histories[t] = &bikeHistory{initial: bikeSnapshot(p.Identities[t])}
				moves[op.ID] = append(moves[op.ID], m)
			}
		}
	}
	return histories, moves
}

// Edits store complete snapshots. Compare each field with what the editor
// saw when the edit was recorded. This includes a pair split or correction
// that has since been replaced or cancelled. Only a changed field is a new
// statement; a copied value follows its predecessor in effective order.
func (p Projection) bikeIdentityCopies() map[string]bikeFields {
	histories, moves := p.bikeIdentityMoves()
	if len(histories) == 0 {
		return nil
	}
	for _, op := range p.journal.recorded {
		if op.Supersedes != "" {
			histories[op.Target].remove(op.Supersedes)
			for _, m := range moves[op.Supersedes] {
				histories[Target{PartTarget, m.PartID}].remove(op.Supersedes)
			}
		}
		for _, m := range moves[op.ID] {
			h := histories[Target{PartTarget, m.PartID}]
			i := p.bikeStatementIndex(h.entries, op)
			v := bikeMoveValues(m)
			h.insert(i, bikeStatement{id: op.ID, at: op.At, inherits: bikeFields{side: !v.fromMove.side, quantity: !v.fromMove.quantity, functions: !v.fromMove.functions}, after: v})
		}
		if h := histories[op.Target]; h != nil && op.Kind == "edit" {
			if item := p.bikeEffects(op).Identity; item != nil {
				h.edit(p.bikeStatementIndex(h.entries, op), op, item)
			}
		}
	}
	return inheritedBikeFields(histories)
}

func inheritedBikeFields(histories map[Target]*bikeHistory) map[string]bikeFields {
	copies := map[string]bikeFields{}
	for _, h := range histories {
		for _, s := range h.entries {
			// Shifter metadata follows a move only. A remote's dated selection
			// can also come from a standalone edit before a later rename.
			copies[s.id] = bikeFields{
				functions: s.inherits.functions,
				side:      s.inherits.side && (s.original.side || s.after.fromMove.side),
				quantity:  s.inherits.quantity && (s.original.quantity || s.after.fromMove.quantity),
			}
		}
	}
	return copies
}

type bikeStatement struct {
	id       string
	at       time.Time
	inherits bikeFields // fields copied when the entry was written
	original bikeFields // fields provided by moves at that time
	after    bikeValues // effective values as of the latest revision
}

type bikeHistory struct {
	initial bikeValues
	entries []bikeStatement
}

func (h *bikeHistory) before(i int) bikeValues {
	if i == 0 {
		return h.initial
	}
	return h.entries[i-1].after
}

func (h *bikeHistory) edit(i int, op Operation, item *Identity) {
	prev, next := h.before(i), bikeSnapshot(item)
	h.insert(i, bikeStatement{
		id: op.ID, at: op.At, original: prev.fromMove, after: next,
		inherits: bikeFields{
			functions: BikePart(sharedCatalog(), item.Definition) == BikeRemote && slices.Equal(next.functions, prev.functions),
			side:      next.side == prev.side,
			quantity:  next.quantity == prev.quantity && next.hasQuantity == prev.hasQuantity,
		},
	})
}

func (h *bikeHistory) insert(i int, s bikeStatement) {
	h.entries = slices.Insert(h.entries, i, s)
	h.update(i)
}

func (h *bikeHistory) remove(id string) {
	if h == nil {
		return
	}
	if i := slices.IndexFunc(h.entries, func(s bikeStatement) bool { return s.id == id }); i >= 0 {
		h.entries = slices.Delete(h.entries, i, i+1)
		h.update(i)
	}
}

// A chronological append only needs its immediate predecessor. A backdate
// or cancellation also changes what subsequent edits inherit.
func (h *bikeHistory) update(i int) {
	prev := h.before(i)
	for ; i < len(h.entries); i++ {
		s := &h.entries[i]
		if s.inherits.functions {
			s.after.functions, s.after.fromMove.functions = prev.functions, prev.fromMove.functions
		}
		if s.inherits.side {
			s.after.side, s.after.fromMove.side = prev.side, prev.fromMove.side
		}
		if s.inherits.quantity {
			s.after.quantity, s.after.hasQuantity, s.after.fromMove.quantity = prev.quantity, prev.hasQuantity, prev.fromMove.quantity
		}
		prev = s.after
	}
}

func (p Projection) bikeEffects(op Operation) Effects {
	if e, ok := p.journal.effects[op.ID]; ok {
		return e
	}
	// Inactive versions are evidence only. A payload that could not be
	// decoded never supplies a value to the projection.
	e, err := DecodeEffects(op)
	if err != nil {
		return Effects{}
	}
	return e
}

func (p Projection) bikeStatementIndex(h []bikeStatement, op Operation) int {
	i := sort.Search(len(h), func(i int) bool { return h[i].at.After(op.At) })
	if i == 0 || !h[i-1].at.Equal(op.At) || op.BeforeID == "" && op.Supersedes == "" {
		return i
	}
	// Anchors and inherited correction positions can put this statement
	// before an earlier recording at the same instant. Reuse journal order.
	// openJournal already validated every prefix.
	active, _ := ActiveOperations(p.journal.recorded[:p.journal.index[op.ID]+1])
	for _, other := range slices.Backward(active) {
		if other.ID == op.ID || i == 0 {
			break
		}
		if h[i-1].id == other.ID {
			i--
		}
	}
	return i
}
