package workshop

import (
	"cmp"
	"fmt"
	"slices"
)

// How long a mounting lasts: until the next entry, in order of effect, that
// names the part or gives its place to another part. The order in which the
// entries were recorded plays no part in it. Where several mountings bring
// the part to that place, the one nearest to the place ends: a tire leaves
// the wheel, not the wheel the bike. What the entry itself states stays.
//
// An entry can give away several places. All parts there leave at once,
// except where that depends on another one leaving: what leaves with its
// assembly neither takes nor blocks a place. Such places are looked at again
// afterwards, and if all depend on each other, all parts leave.
//
// So a cancelled entry leaves no trace, a corrected one counts as if it had
// been recorded like that from the start, and names decide nothing. Whether
// an entry may take the place of a part it does not name is asked when it is
// saved, see CheckPlaces.

// displacement is a place that an entry took from a part without naming it.
type displacement struct {
	change string // the entry
	part   string // leaves; it brought the part that held the place, or is it
	// claimant lists the parts whose mountings bring another one to the place.
	claimant []string
	held     []ContradictingEntry // what had brought the part there
	conflict error                // says that the two exclude each other
}

// claim is a place that a part takes on the gear or in what it sits in.
type claim struct {
	part      string
	slot      mountSlot
	exclusive bool
	mounts    []string // the parts whose mountings bring it there, nearest first
	brought   bool     // by the change, with one of them
	yields    string   // nearest of them that the change does not name
}

// collision is a place that the change gives to one part while another one,
// which has to yield, still holds it.
type collision struct{ taker, holder claim }

// makeRoom takes off the parts whose place the change gives to another one
// and adds that to its moves. Two parts that remain at one place are a
// contradiction, which BuildTimeline refuses.
func (r *assemblyReplay) makeRoom(c *Change) error {
	stated, before := slices.Clip(c.Moves), len(r.history.displaced)
	named := map[string]bool{}
	for _, m := range stated {
		named[m.PartID] = true
	}
	c.Moves = stated
	for {
		all, err := r.collisions(stated, named)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			break
		}
		yields := map[string]bool{}
		for _, x := range r.settled(all) {
			_, held := r.chain(x.holder.part)
			_, given := r.chain(x.taker.part)
			yields[x.holder.yields] = true
			r.history.displaced = append(r.history.displaced, displacement{change: c.ID, part: x.holder.yields, claimant: x.taker.mounts, held: held[:len(x.holder.mounts)],
				conflict: contradiction(&slotConflictError{x.taker.slot.slot, [2]Move{r.mounts[x.holder.part], r.mounts[x.taker.part]}}, slices.Concat(given, held)...)})
		}
		for part := range yields {
			r.placed[part] = entryAt(c.At, c.Order, Target{PartTarget, part})
			r.stated[part] = nil
			r.mount(Move{PartID: part})
			c.Moves = append(c.Moves, Move{PartID: part})
		}
	}
	slices.SortFunc(c.Moves[len(stated):], func(a, b Move) int { return cmp.Compare(a.PartID, b.PartID) })
	slices.SortFunc(r.history.displaced[before:], func(a, b displacement) int {
		return cmp.Or(cmp.Compare(a.part, b.part), slices.Compare(a.claimant, b.claimant), cmp.Compare(a.conflict.Error(), b.conflict.Error()))
	})
	return nil
}

// settled leaves out the collisions that can vanish with another one: the
// taker leaves its place, or the part that yields leaves in an assembly.
// Without any others, all count.
func (r *assemblyReplay) settled(all []collision) []collision {
	yields := map[string]bool{}
	for _, x := range all {
		yields[x.holder.yields] = true
	}
	leaves := func(id string) bool { return yields[id] }
	open := slices.DeleteFunc(slices.Clone(all), func(x collision) bool {
		taker, _ := r.chain(x.taker.part)
		holder, _ := r.chain(x.holder.yields)
		return slices.ContainsFunc(taker, leaves) || slices.ContainsFunc(holder[1:], leaves)
	})
	if len(open) == 0 {
		return all
	}
	return open
}

// collisions lists every place that the change gives to a part while another
// part holds it: both kinds of slot that mountGraph.resolve enforces.
func (r *assemblyReplay) collisions(stated []Move, named map[string]bool) ([]collision, error) {
	locations := map[string]assemblyPosition{}
	moved := make([]Target, len(stated))
	for i, m := range stated {
		moved[i] = Target{PartTarget, m.PartID}
	}
	taken := map[mountSlot][]claim{}
	var holders []Target
	for id := range r.affected(moved) {
		claims, err := r.claims(id, named, locations)
		if err != nil {
			return nil, err
		}
		for _, c := range claims {
			if c.brought {
				taken[c.slot] = append(taken[c.slot], c)
				holders = append(holders, directParent(c.slot.parent, c.slot.gear))
			}
		}
	}
	var out []collision
	for id := range r.affected(holders) {
		claims, err := r.claims(id, named, locations)
		if err != nil {
			return nil, err
		}
		for _, a := range claims {
			for _, b := range taken[a.slot] {
				if a.part != b.part && (a.exclusive || b.exclusive) && a.yields != "" && (!a.brought || b.yields == "") {
					out = append(out, collision{taker: b, holder: a})
				}
			}
		}
	}
	return out, nil
}

// claims lists the places a mounted part takes: in what it sits in, and on the
// gear if an assembly brings it to a position there.
func (r *assemblyReplay) claims(id string, named map[string]bool, locations map[string]assemblyPosition) ([]claim, error) {
	m := r.mounts[id]
	exclusive := r.definition(directParent(m.ParentID, m.GearID)).holdsOne(r.definition(Target{PartTarget, id}), m.Slot)
	var out []claim
	add := func(slot mountSlot, mounts []string) {
		c := claim{part: id, slot: slot, exclusive: exclusive, mounts: mounts}
		for _, part := range slices.Backward(mounts) {
			if named[part] {
				c.brought = true
			} else {
				c.yields = part
			}
		}
		out = append(out, c)
	}
	if m.Slot != "" {
		add(mountSlot{gear: m.GearID, parent: m.ParentID, slot: m.Slot}, []string{id})
	}
	if m.ParentID != "" {
		if err := r.locate(id, locations); err != nil {
			return nil, err
		}
		if at := locations[id]; at.gear != "" && at.slot != "" && len(at.positions) > 0 {
			mounts, _ := r.chain(id)
			add(mountSlot{gear: at.gear, slot: at.slot}, mounts)
		}
	}
	return out, nil
}

// chain lists a part and the assemblies it sits in, and what brought each of
// them to its place.
func (r *assemblyReplay) chain(id string) (parts []string, entries []ContradictingEntry) {
	for ; id != ""; id = r.mounts[id].ParentID {
		parts, entries = append(parts, id), append(entries, r.placed[id])
	}
	return parts, entries
}

// PlannedEntries tells CheckPlaces which entries PlanMountings made.
type PlannedEntries struct {
	IDs   map[string]bool
	Asked map[string]bool // the parts that the findings of the plan ask about
	// Recorded holds the mountings before the change.
	Recorded Timeline
}

// settles reports whether a planned entry may take the place of the part: the
// user is asked about it, or its mounting ended at that time already, as when
// the plan writes the entry again that ended it.
func (e PlannedEntries) settles(op Operation, part string) bool {
	return e.IDs[op.ID] && (e.Asked[part] || slices.ContainsFunc(e.Recorded.Direct, func(s DirectSpan) bool {
		return s.PartID == part && s.End.Equal(op.At)
	}))
}

// CheckPlaces refuses entries about to be saved that put a part to a place
// which another part still holds that they do not name: the user has to say
// what happens to it. A correction may only do so where the entry it corrects
// already gave that place away. It and a cancellation can change which of the
// other parts yields, and so can a new entry for later ones; the comparison
// of the mountings shows that.
//
// before is the account without the conversions among the entries. Such an
// entry places what the converted gear carried anew, throughout the history.
func (p Projection) CheckPlaces(before Projection, added []Operation, plan PlannedEntries) error {
	converted := slices.ContainsFunc(added, func(op Operation) bool { return op.Kind == "conversion" })
	for _, d := range p.Assembly.displaced {
		i := slices.IndexFunc(added, func(op Operation) bool {
			return op.ID == d.change || op.Kind == "takeover" && slices.ContainsFunc(p.Legacy.Baseline, func(c Change) bool { return c.ID == d.change })
		})
		if i < 0 && (!converted || slices.ContainsFunc(before.Assembly.displaced, func(o displacement) bool { return o.change == d.change && o.part == d.part })) ||
			i >= 0 && (plan.settles(added[i], d.part) || p.backdated(d, added[i]) || p.gaveAway(d, added[i])) {
			continue
		}
		return p.nameEntries(fmt.Errorf("change %q: %w", d.change, d.conflict))
	}
	return nil
}

// backdated reports whether a part came to the place only with an entry that
// was recorded after the one which takes the place from it.
func (p Projection) backdated(d displacement, op Operation) bool {
	return slices.ContainsFunc(p.Operations, func(o Operation) bool {
		return o.Sequence > op.Sequence && slices.ContainsFunc(d.held, func(e ContradictingEntry) bool { return e.order == o.Order && e.at.Equal(o.At) })
	})
}

// gaveAway reports whether the entry that op corrects gave the same place to
// a part, whichever it was and whenever that was.
func (p Projection) gaveAway(d displacement, op Operation) bool {
	at, corrects := p.journal.index[op.Supersedes]
	if !corrects {
		return false
	}
	prior, err := DecodeEffects(p.journal.recorded[at])
	if err != nil {
		return false
	}
	type place struct {
		parent Target
		slot   string
	}
	placeOf := func(m Move) place { return place{p.holder(directParent(m.ParentID, m.GearID)), m.Slot} }
	for _, m := range p.journal.effects[op.ID].Moves {
		if slices.Contains(d.claimant, p.current(Target{PartTarget, m.PartID}).ID) &&
			!slices.ContainsFunc(prior.Moves, func(was Move) bool { return placeOf(was) == placeOf(m) }) {
			return false
		}
	}
	return true
}
