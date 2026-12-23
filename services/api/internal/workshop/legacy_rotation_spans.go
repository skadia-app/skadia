package workshop

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// legacyRotationWindow is the mounting window of one legacy rotation member
// that the recorded swaps prove. The legacy swap deactivated the mounted
// member, stamped its swap time and activated the next position, so the
// swap time of a member's predecessor starts its window and its own swap
// time ends it.
type legacyRotationWindow struct {
	group, gear string
	// start and end bound the proven window; a zero start keeps the legacy
	// start and a zero end keeps the member mounted.
	start, end time.Time
	// reserve marks a member that is not mounted at the takeover; never
	// marks one that the swaps prove was never mounted.
	reserve, never bool
	// legacyStart and legacyEnd bound the window the legacy totals of the
	// part counted, set when the part had exactly one such window.
	legacyStart, legacyEnd time.Time
	counted                bool
	// complete marks a member of a group whose swaps never wrapped around.
	complete bool
}

// rotationWindows derives the proven windows of every rotation member. A
// group whose evidence contradicts the legacy swap order keeps its legacy
// mounts and stays a review case. Only a group whose swaps never wrapped
// around is complete; otherwise the time before the known windows stays
// unknown and the group is a review case.
func (r *LegacyReport) rotationWindows(items map[Target]LegacyItem, histories map[string]*legacyHistory) map[string]*legacyRotationWindow {
	out := map[string]*legacyRotationWindow{}
	r.rotated = map[string][]string{}
	for _, g := range r.Evidence.rotationGroups() {
		windows, complete := r.groupWindows(g, items, histories)
		if windows == nil {
			continue
		}
		for _, m := range g.members {
			windows[m.PartID].complete = complete
			out[m.PartID] = windows[m.PartID]
			r.rotated[g.ID] = append(r.rotated[g.ID], m.PartID)
		}
		if !complete {
			r.conflict(Target{GearTarget, g.GearID}, LegacyReference{legacyRotationGroup, g.ID}, "rotation_history_incomplete")
		}
	}
	return out
}

func (r *LegacyReport) groupWindows(g legacyGroup, items map[Target]LegacyItem, histories map[string]*legacyHistory) (map[string]*legacyRotationWindow, bool) {
	list := g.members
	if g.ID == "" || g.GearID == "" || len(list) < 2 || !items[Target{GearTarget, g.GearID}].confirmed() {
		return nil, false
	}
	active := -1
	swapped := false
	for i, m := range list {
		item, ok := items[Target{PartTarget, m.PartID}]
		h := histories[m.PartID]
		if m.PartID == "" || !ok || !item.confirmed() || item.State != "active" || item.GearID != g.GearID || item.ParentID != "" ||
			item.Slot != items[Target{PartTarget, list[0].PartID}].Slot || !item.RemovedAt.IsZero() || h == nil || len(h.swaps) > 0 || m.Active == nil ||
			m.misplaced || m.shared || m.LastSwappedAt.After(r.At) {
			return nil, false
		}
		if *m.Active {
			if active >= 0 {
				return nil, false
			}
			active = i
		}
		swapped = swapped || !m.LastSwappedAt.IsZero()
	}
	if active < 0 || !swapped {
		return nil, false
	}
	n := len(list)
	pred := func(i int) legacyGroupMember { return list[(i+n-1)%n] }
	// The active member was activated by the latest swap, that of its
	// predecessor.
	latest := pred(active).LastSwappedAt
	for _, m := range list {
		if m.LastSwappedAt.After(latest) {
			return nil, false
		}
	}
	if latest.IsZero() {
		return nil, false
	}
	windows := make(map[string]*legacyRotationWindow, n)
	complete := list[active].LastSwappedAt.IsZero()
	for i, m := range list {
		w := &legacyRotationWindow{group: g.ID, gear: g.GearID}
		switch {
		case i == active:
			w.start = latest
		case m.LastSwappedAt.IsZero():
			w.reserve, w.never = true, i > active || complete
			if i < active {
				// A member before the active one was skipped by a swap.
				return nil, false
			}
		default:
			w.reserve, w.end = true, m.LastSwappedAt
			if p := pred(i).LastSwappedAt; !p.IsZero() && p.Before(w.end) {
				w.start = p
			} else if i == 0 && complete {
				// The first member was mounted when the group started; its
				// legacy start stands.
			} else {
				// An earlier cycle hides the start of this window.
				w.start, complete = w.end, false
			}
		}
		if i < active && i > 0 && !pred(i).LastSwappedAt.Before(m.LastSwappedAt) {
			complete = false
		}
		windows[m.PartID] = w
	}
	if complete {
		for i := range active {
			if list[i].LastSwappedAt.IsZero() {
				complete = false
			}
		}
		for i := active + 1; i < n; i++ {
			if !list[i].LastSwappedAt.IsZero() {
				complete = false
			}
		}
	}
	return windows, complete
}

// clip limits a member's legacy spans on its rotation gear to the proven
// window and remembers the single open span the legacy totals counted.
func (w *legacyRotationWindow) clip(spans []*legacyMount, at time.Time) {
	var counted []*legacyMount
	for _, m := range spans {
		if m.rejected || m.GearID != w.gear || m.ParentID != "" {
			continue
		}
		if m.end.IsZero() {
			counted = append(counted, m)
		}
	}
	if len(counted) == 1 {
		w.legacyStart, w.legacyEnd, w.counted = counted[0].start, at, true
	}
	for _, m := range spans {
		if m.rejected || m.GearID != w.gear || m.ParentID != "" {
			continue
		}
		if w.never {
			m.rejected = true
			continue
		}
		if m.start.Before(w.start) {
			m.start = w.start
		}
		if !w.end.IsZero() && (m.end.IsZero() || m.end.After(w.end)) {
			m.end = w.end
		}
		if !m.end.IsZero() && !m.start.Before(m.end) {
			m.rejected = true
		}
	}
}

// PlaceRotations puts the reconstructed members of each rotation group on
// the one rotation slot of the gear's layout that takes all of them, so
// that the group can be taken over at that position. Where another part held
// the slot at the same time, the positions stay open.
func (r *LegacyReport) PlaceRotations(registry catalog.Registry, definitions map[Target]AssemblyDefinition) {
	for _, g := range r.Evidence.Rotations {
		gear, ids := g.GearID, r.rotated[g.ID]
		if len(ids) == 0 {
			continue
		}
		slots := slices.DeleteFunc(rotationSlots(registry, definitions[Target{GearTarget, gear}]), func(slot catalog.WorkshopSlot) bool {
			return slices.ContainsFunc(ids, func(id string) bool {
				return !definitions[Target{PartTarget, id}].matches(registry, slot.ComponentType)
			})
		})
		if len(slots) != 1 {
			continue
		}
		placed := slices.Clone(r.Baseline)
		for i := range placed {
			placed[i].Moves = slices.Clone(placed[i].Moves)
			for j, m := range placed[i].Moves {
				if m.GearID == gear && m.Slot == "" && slices.Contains(ids, m.PartID) {
					placed[i].Moves[j].Slot, placed[i].Moves[j].Exclusive = slots[0].Key, true
				}
			}
		}
		if _, err := BuildTimeline(placed); err == nil {
			r.Baseline = placed
		}
	}
}
