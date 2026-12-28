package workshop

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// Codes of the findings of MountingEffects.
const (
	// MountingIneffective: the part keeps the mountings recorded so far.
	MountingIneffective = "mountIneffective"
	// MountingShortens: the part's own recorded mounting ends earlier.
	MountingShortens = "mountShortens"
	// MountingLimited: the new mounting ends where a recorded one begins.
	MountingLimited = "mountLimited"
	// MountingChanges: the recorded mounting of a part that no entry names ends
	// at another time.
	MountingChanges = "mountChanges"
)

// MountingEffect says how a mounting that new entries add meets the recorded
// mounting [Start, End) of Other. Until is the end the replay gives the new
// mounting, or with MountingChanges the recorded one, zero while it is open.
// Resumes is when the recorded one goes on after Until, zero if it does not.
type MountingEffect struct {
	Code             string
	OperationID      string
	PartID           string
	Other            string
	GearID, ParentID string
	Start, End       time.Time
	Until, Resumes   time.Time
}

// MountingEffects compares the mountings before and after the entries added.
// It reports the recorded mounting a backdated one meets, and entries without
// any effect. Moving a part away from where it is mounted today is what a
// transfer says and no finding. Corrections are left out, and the caller
// leaves out what PlanMountings planned, which has findings of its own; what
// either changes for other parts is told by ChangedMountings.
func MountingEffects(before, after Projection, added []Operation) ([]MountingEffect, error) {
	old, next := joinedSpans(before.Timeline.Direct), joinedSpans(after.Timeline.Direct)
	current := func(kind, id string) string { return after.current(Target{kind, id}).ID }
	moves := make([][]Move, len(added))
	named := map[string]bool{}
	work := map[string]bool{}
	for i, op := range added {
		if op.Kind != "move" && op.Kind != "work" {
			continue
		}
		e, err := DecodeEffects(op)
		if err != nil {
			return nil, err
		}
		work[op.ID] = len(e.Actions) > 0 || e.State != ""
		for _, m := range e.Moves {
			m.PartID, m.GearID, m.ParentID = current(PartTarget, m.PartID), current(GearTarget, m.GearID), current(PartTarget, m.ParentID)
			moves[i] = append(moves[i], m)
			named[m.PartID] = true
		}
	}
	same := func(part string) bool { return slices.EqualFunc(old[part], next[part], mountSpan.equal) }
	var out []MountingEffect
	for i, op := range added {
		if op.Supersedes != "" || len(moves[i]) == 0 {
			continue
		}
		at := op.At.UTC()
		finding := func(code, part, other string, s mountSpan) MountingEffect {
			return MountingEffect{Code: code, OperationID: op.ID, PartID: part, Other: other, GearID: s.place.gear, ParentID: s.place.parent, Start: s.start, End: s.end}
		}
		changed := work[op.ID]
		for _, m := range moves[i] {
			changed = changed || !same(m.PartID)
		}
		for _, m := range moves[i] {
			place := mountPlace{m.GearID, m.ParentID, m.Slot, m.BikePosition, m.PositionReason}
			if place.free() {
				continue
			}
			if !changed {
				f := finding(MountingIneffective, m.PartID, m.PartID, mountSpan{})
				for _, s := range old[m.PartID] {
					if s.window().Contains(at) {
						f = finding(MountingIneffective, m.PartID, m.PartID, s)
					}
				}
				out = append(out, f)
				continue
			}
			var until time.Time
			placed := false
			for _, s := range next[m.PartID] {
				if s.place.sameSlot(place) && s.window().Contains(at) {
					until, placed = s.end, true
				}
			}
			if !placed {
				continue
			}
			met := false
			meet := func(code, part string, s mountSpan) {
				f := finding(code, m.PartID, part, s)
				f.Until, met = until, true
				out = append(out, f)
			}
			for _, s := range old[m.PartID] {
				switch {
				case s.place.sameSlot(place):
				case s.window().Contains(at) && !s.end.IsZero():
					meet(MountingShortens, m.PartID, s)
				case !until.IsZero() && s.start.Equal(until):
					meet(MountingLimited, m.PartID, s)
				}
			}
			for _, part := range slices.Sorted(maps.Keys(old)) {
				if named[part] {
					continue
				}
				for _, s := range old[part] {
					if !met && !until.IsZero() && s.start.Equal(until) && s.place.sameSlot(place) {
						meet(MountingLimited, part, s)
					}
				}
			}
		}
	}
	return out, nil
}

// ChangedMountings reports the recorded mountings that end at another time
// although none of the entries added names their part: these take its place,
// or a correction or cancellation no longer does.
func ChangedMountings(before, after Projection, added []Operation) ([]MountingEffect, error) {
	named := map[string]bool{}
	var cause string
	for _, op := range added {
		e, err := DecodeEffects(op)
		if err != nil {
			return nil, err
		}
		moves := e.Moves
		if at, corrects := after.journal.index[op.Supersedes]; corrects && op.Kind == "cancel" {
			if e, err = DecodeEffects(after.journal.recorded[at]); err != nil {
				return nil, err
			}
			moves = e.Moves
		}
		for _, m := range moves {
			named[after.current(Target{PartTarget, m.PartID}).ID] = true
			cause = cmp.Or(cause, op.ID)
		}
	}
	if cause == "" {
		return nil, nil
	}
	old, next := joinedSpans(before.Timeline.Direct), joinedSpans(after.Timeline.Direct)
	var out []MountingEffect
	for _, part := range slices.Sorted(maps.Keys(old)) {
		if named[part] {
			continue
		}
		for _, s := range old[part] {
			until := s.start // Nothing remains unless it is found.
			var resumes time.Time
			for _, n := range next[part] {
				// A mounting that now lasts longer can cover the start of a later one.
				if n.place == s.place && !n.start.After(s.start) && (n.end.IsZero() || n.end.After(s.start)) {
					until = n.end
				}
				// Another entry can mount the part there again within the same mounting.
				if n.place == s.place && resumes.IsZero() && n.start.After(s.start) && (s.end.IsZero() || n.start.Before(s.end)) {
					resumes = n.start
				}
			}
			if !until.Equal(s.end) {
				out = append(out, MountingEffect{Code: MountingChanges, OperationID: cause, PartID: part, Other: part,
					GearID: s.place.gear, ParentID: s.place.parent, Start: s.start, End: s.end, Until: until, Resumes: resumes})
			}
		}
	}
	return out, nil
}
