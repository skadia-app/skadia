package workshop

import (
	"cmp"
	"slices"
	"time"
)

// A location proves a root, not the parent edge visible today. Keep those
// facts separate until the takeover instant.
type legacyMount struct {
	Move
	start, end time.Time
	source     LegacyReference
	rejected   bool
	// outside is where the location of a fill was recorded before the
	// takeover put it inside the assembly.
	outside Move
}

type legacyHistory struct {
	locations     []LegacyLocation
	swaps         []LegacySwap
	ambiguousSwap bool
}

func (r *LegacyReport) project(items map[Target]LegacyItem) error {
	histories := map[string]*legacyHistory{}
	for _, item := range r.Evidence.Items {
		if item.Target.Kind == PartTarget {
			histories[item.Target.ID] = &legacyHistory{}
		}
	}
	for _, loc := range r.Evidence.Locations {
		h := histories[loc.PartID]
		if h != nil {
			h.locations = append(h.locations, loc)
		}
	}
	r.addSwaps(histories)
	r.rotationParts = r.rotationWindows(items, histories)
	var mounts []*legacyMount
	for _, item := range r.Evidence.Items {
		if !item.confirmed() {
			r.conflict(item.Target, item.ref(), "unconfirmed_item")
			continue
		}
		consistent := item.Retired == nil || *item.Retired == (item.State == "retired")
		when, source := r.At, legacyUndated
		var rotation *legacyRotationWindow
		if !item.RetiredAt.IsZero() {
			consistent = consistent && item.State == "retired" && !item.RetiredAt.After(r.At)
			when, source = item.RetiredAt, "retired_at"
		}
		if item.RemovedAt.After(r.At) || item.State == "active" && !item.RemovedAt.IsZero() {
			consistent = false
		}
		if item.Target.Kind == PartTarget {
			h := histories[item.Target.ID]
			fill := slices.Contains(r.Evidence.Fills, item.Target.ID)
			rotation = r.rotationParts[item.Target.ID]
			mounts = append(mounts, r.partMounts(items, item, h, consistent, fill, rotation)...)
			if item.State == "retired" {
				for _, s := range h.swaps {
					if s.OldPartID == item.Target.ID && (item.RemovedAt.IsZero() || item.RemovedAt.Equal(s.At)) {
						when, source = s.At, legacySwap
					}
				}
			}
		}
		if consistent {
			r.Statuses = append(r.Statuses, LegacyStatus{Target: item.Target, At: when.UTC(), Source: source, State: item.State,
				Reserve: item.Target.Kind == PartTarget && rotation != nil && rotation.reserve})
		} else {
			r.statusConflict(item.Target)
		}
	}
	if err := r.settleStatuses(mounts); err != nil {
		return err
	}
	r.projectChanges(mounts)
	return nil
}

// settleStatuses compares the statuses with the mounts by the rule of the
// replay. The older records kept both apart, so a part may have been mounted
// again after the swap that retired it. Its last status then holds from the
// takeover on, and since when it applied is a question for the user. A fill
// dated after the retirement of its assembly keeps the recorded gear.
func (r *LegacyReport) settleStatuses(mounts []*legacyMount) error {
	l, err := BuildLifecycle(Timeline{}, r.statusChanges())
	if err != nil {
		return err
	}
	contradicts := func(m *legacyMount, part string) bool {
		return !m.rejected && l.checkMount(DirectSpan{PartID: m.PartID, GearID: m.GearID, ParentID: m.ParentID, Slot: m.Slot, Start: m.start, End: m.end}, part) != nil
	}
	used := map[string]bool{}
	for _, m := range mounts {
		used[m.PartID] = used[m.PartID] || contradicts(m, m.PartID)
	}
	for i, s := range r.Statuses {
		if s.Target.Kind == PartTarget && used[s.Target.ID] {
			r.Statuses[i].At, r.Statuses[i].Source = r.At, legacyUndated
			r.statusConflict(s.Target)
		}
	}
	if l, err = BuildLifecycle(Timeline{}, r.statusChanges()); err != nil {
		return err
	}
	for _, m := range mounts {
		if m.ParentID == "" || !contradicts(m, m.ParentID) {
			continue
		}
		r.conflict(Target{PartTarget, m.PartID}, m.source, "parent_conflict")
		m.Move, m.end, m.rejected = m.outside, r.At, m.outside.GearID == ""
	}
	return nil
}

// statusConflict asks since when the status of an item applies. The status of
// a fill follows its assembly, so there the open question is the assembly.
func (r *LegacyReport) statusConflict(target Target) {
	ref := LegacyItem{Target: target}.ref()
	if target.Kind == PartTarget && slices.Contains(r.Evidence.Fills, target.ID) {
		r.conflict(target, ref, "parent_conflict")
		return
	}
	r.conflict(target, ref, "status_conflict")
}

func (i LegacyItem) confirmed() bool {
	return i.Target.ID != "" && Confirmed(i.Review)
}

// retired reports whether any of the records says so.
func (i LegacyItem) retired() bool {
	return i.State == StatusRetired || i.Retired != nil && *i.Retired
}

func (r *LegacyReport) partMounts(items map[Target]LegacyItem, item LegacyItem, h *legacyHistory, consistent, fill bool, rotation *legacyRotationWindow) []*legacyMount {
	id := item.Target.ID
	consistent = consistent && !h.ambiguousSwap
	active := consistent && item.State == "active"
	var spans []*legacyMount
	for _, l := range h.locations {
		ref := LegacyReference{legacyLocation, l.ID}
		if !items[Target{GearTarget, l.GearID}].confirmed() || l.Start.IsZero() || l.Start.After(r.At) || l.End.After(r.At) || !l.End.IsZero() && !l.Start.Before(l.End) {
			r.conflict(item.Target, ref, "invalid_location")
			continue
		}
		spans = append(spans, &legacyMount{PartID: id, GearID: l.GearID, start: l.Start, end: l.End, source: ref})
	}
	// A transfer changes gear_id without changing installed_at. Only use
	// installed_at as the original root when no assignment contradicts it.
	if !item.InstalledAt.IsZero() && len(h.locations) == 0 {
		if item.InstalledAt.After(r.At) || item.RemovedAt.After(r.At) || !item.RemovedAt.IsZero() && !item.InstalledAt.Before(item.RemovedAt) || !items[Target{GearTarget, item.GearID}].confirmed() {
			r.conflict(item.Target, item.ref(), "invalid_location")
		} else {
			spans = append(spans, &legacyMount{PartID: id, GearID: item.GearID, start: item.InstalledAt, end: item.RemovedAt, source: item.ref()})
		}
	}
	// The old swap writer did not close an open assignment, nor did it
	// create one for the successor. A swap alone proves no predecessor start.
	for _, s := range h.swaps {
		ref := LegacyReference{legacySwap, s.ID}
		if !items[Target{GearTarget, s.GearID}].confirmed() {
			r.conflict(item.Target, ref, "invalid_swap")
			continue
		}
		incoming := s.NewPartID == id
		matched := false
		for _, m := range spans {
			if m.GearID != s.GearID {
				continue
			}
			if incoming && !m.start.Equal(s.At) || !incoming && (!m.start.Before(s.At) || !m.end.IsZero() && m.end.Before(s.At)) {
				continue
			}
			matched = true
			if m.Slot != "" && m.Slot != s.Slot || !incoming && !m.end.IsZero() && !m.end.Equal(s.At) {
				m.rejected = true
				r.conflict(item.Target, ref, "swap_conflict")
				continue
			}
			m.Slot = s.Slot
			if !incoming {
				m.end = s.At
			}
		}
		if !matched {
			if incoming {
				spans = append(spans, &legacyMount{PartID: id, GearID: s.GearID, Slot: s.Slot, start: s.At, source: ref})
			} else {
				r.conflict(item.Target, ref, "missing_predecessor_start")
			}
		}
	}
	for _, m := range spans {
		if m.GearID == item.GearID && m.end.IsZero() && !item.RemovedAt.IsZero() && item.RemovedAt.After(m.start) && !item.RemovedAt.After(r.At) && !active {
			m.end = item.RemovedAt
		}
	}
	// The old writer could transfer a swap successor without ever
	// opening an assignment on its first gear. No evidence dates the gap.
	for _, m := range spans {
		if m.source.Kind != legacySwap || !m.end.IsZero() {
			continue
		}
		for _, l := range h.locations {
			if l.Start.After(m.start) {
				r.conflict(item.Target, m.source, "missing_removal")
				m.rejected = true
				break
			}
		}
	}
	if rotation != nil {
		rotation.clip(spans, r.At)
	}
	r.rejectOverlaps(spans, "overlap")
	if rotation != nil && rotation.reserve {
		// A rotation member in reserve stays mounted only in its windows.
		return spans
	}
	currentRoot := len(h.locations) == 0 && len(h.swaps) == 0 && item.InstalledAt.IsZero()
	var open *legacyMount
	for _, m := range spans {
		if m.rejected || !m.end.IsZero() {
			continue
		}
		if !active || m.GearID != item.GearID || item.Slot != "" && m.Slot != "" && m.Slot != item.Slot {
			r.conflict(item.Target, m.source, "mount_conflict")
			m.rejected = true
			continue
		}
		if item.ParentID == "" && (m.Slot != "" || item.Slot == "") {
			return spans
		}
		// The current slot alone does not date a historical slot change.
		m.end = r.At
		if m.start.Equal(r.At) {
			m.rejected = true
		} else {
			open = m
		}
		currentRoot = true
	}
	if !consistent || item.State == "retired" {
		return spans
	}
	current := Move{PartID: id, Slot: item.Slot}
	if item.ParentID != "" {
		parent := items[Target{PartTarget, item.ParentID}]
		// Nothing can sit inside a fill.
		if !parent.confirmed() || slices.Contains(r.Evidence.Fills, item.ParentID) || item.GearID != "" && parent.GearID != "" && parent.GearID != item.GearID || !active && parent.State == "active" {
			r.conflict(item.Target, item.ref(), "parent_conflict")
			return spans
		}
		current.ParentID = item.ParentID
		// A fill cannot be transferred or stored on its own: the dated
		// location reaching the takeover already lay inside today's parent.
		if fill && open != nil {
			open.outside, open.Move = open.Move, current
			open.end = time.Time{}
			return spans
		}
		// A retired assembly may have kept its parts or lost them to its
		// successor. The records name neither.
		if parent.retired() {
			r.conflict(item.Target, item.ref(), "parent_conflict")
			return spans
		}
	} else if active {
		if !items[Target{GearTarget, item.GearID}].confirmed() || item.Slot == "" || !currentRoot {
			r.conflict(item.Target, item.ref(), "unconfirmed_mount")
			return spans
		}
		current.GearID = item.GearID
	} else {
		return spans
	}
	return append(spans, &legacyMount{Move: current, start: r.At, source: item.ref()})
}

// Quarantine entire overlapping clusters rather than arbitrarily selecting
// a winning row. Repeated evidence for the same interval projects once.
func (r *LegacyReport) rejectOverlaps(spans []*legacyMount, code string) {
	slices.SortStableFunc(spans, func(a, b *legacyMount) int { return a.start.Compare(b.start) })
	var last *legacyMount
	for _, m := range spans {
		if m.rejected {
			continue
		}
		if last != nil && (last.end.IsZero() || m.start.Before(last.end)) {
			m.rejected = true
			if last.PartID == m.PartID && last.GearID == m.GearID && last.start.Equal(m.start) && last.end.Equal(m.end) && last.Slot == m.Slot {
				r.conflict(Target{PartTarget, m.PartID}, m.source, "duplicate_location")
				continue
			}
			if !last.rejected {
				r.conflict(Target{PartTarget, last.PartID}, last.source, code)
			}
			r.conflict(Target{PartTarget, m.PartID}, m.source, code)
			last.rejected = true
			if last.end.IsZero() || !m.end.IsZero() && m.end.Before(last.end) {
				continue
			}
		}
		last = m
	}
}

func (r *LegacyReport) projectChanges(mounts []*legacyMount) {
	slots := map[mountSlot][]*legacyMount{}
	var ordered []mountSlot
	parents := map[string]*legacyMount{}
	for _, m := range mounts {
		if m.rejected {
			continue
		}
		if m.ParentID != "" {
			parents[m.PartID] = m
		}
		if m.Slot == "" {
			continue
		}
		key := mountSlot{gear: m.GearID, parent: m.ParentID, slot: m.Slot}
		if slots[key] == nil {
			ordered = append(ordered, key)
		}
		slots[key] = append(slots[key], m)
		m.Exclusive = true
	}
	for _, key := range ordered {
		r.rejectOverlaps(slots[key], "slot_conflict")
	}
	// Parent IDs are present-day evidence only. Detect cycles even when an
	// assembly has no root gear, without discarding unrelated history.
	visited := map[string]string{}
	for _, m := range mounts {
		if m.ParentID == "" || visited[m.PartID] != "" {
			continue
		}
		for p := m; p != nil && !p.rejected; p = parents[p.ParentID] {
			if head := visited[p.PartID]; head != "" {
				if head == m.PartID {
					for c := p; c != nil && !c.rejected; c = parents[c.ParentID] {
						c.rejected = true
						r.conflict(Target{PartTarget, c.PartID}, c.source, "parent_cycle")
					}
				}
				break
			}
			visited[p.PartID] = m.PartID
		}
	}
	changes := map[time.Time]map[string]Move{}
	put := func(at time.Time, move Move) {
		at = at.UTC()
		if changes[at] == nil {
			changes[at] = map[string]Move{}
		}
		changes[at][move.PartID] = move
	}
	for _, m := range mounts {
		if !m.rejected && !m.end.IsZero() {
			put(m.end, Move{PartID: m.PartID})
		}
	}
	for _, m := range mounts {
		if !m.rejected {
			put(m.start, m.Move)
		}
	}
	for at, moves := range changes {
		c := Change{At: at, ID: "legacy:" + at.Format(time.RFC3339Nano)}
		for _, move := range moves {
			c.Moves = append(c.Moves, move)
		}
		slices.SortFunc(c.Moves, func(a, b Move) int { return cmp.Compare(a.PartID, b.PartID) })
		r.Baseline = append(r.Baseline, c)
	}
	slices.SortFunc(r.Baseline, func(a, b Change) int { return a.At.Compare(b.At) })
}

func (r *LegacyReport) addSwaps(histories map[string]*legacyHistory) {
	type slotTime struct {
		gear, slot string
		at         time.Time
	}
	first := map[slotTime]LegacySwap{}
	ambiguous := map[slotTime]bool{}
	for _, swap := range r.Evidence.Swaps {
		key := slotTime{swap.GearID, swap.Slot, swap.At}
		if old, ok := first[key]; ok && (old.OldPartID != swap.OldPartID || old.NewPartID != swap.NewPartID) {
			ambiguous[key] = true
		}
		if _, ok := first[key]; !ok {
			first[key] = swap
		}
	}
	for _, swap := range r.Evidence.Swaps {
		ref := LegacyReference{legacySwap, swap.ID}
		gear := Target{GearTarget, swap.GearID}
		key := slotTime{swap.GearID, swap.Slot, swap.At}
		if ambiguous[key] {
			r.conflict(gear, ref, "swap_conflict")
			for _, id := range []string{swap.OldPartID, swap.NewPartID} {
				if h := histories[id]; h != nil {
					h.ambiguousSwap = true
				}
			}
			continue
		}
		if first[key].ID != swap.ID {
			r.conflict(gear, ref, "duplicate_swap")
			continue
		}
		if swap.At.IsZero() || swap.At.After(r.At) || swap.GearID == "" || swap.Slot == "" || swap.OldPartID == swap.NewPartID {
			r.conflict(gear, ref, "invalid_swap")
			continue
		}
		for _, id := range []string{swap.OldPartID, swap.NewPartID} {
			if h := histories[id]; h != nil {
				h.swaps = append(h.swaps, swap)
			} else {
				r.conflict(gear, ref, "missing_counterpart")
			}
		}
	}
}
