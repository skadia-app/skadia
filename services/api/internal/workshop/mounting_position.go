package workshop

import (
	"cmp"
	"slices"
	"time"
)

type mountedSide struct {
	at               time.Time
	position, reason string
}

func documentsSide(reason string) bool { return reason == "precision" || reason == "pair" }

func (x *mountingPlan) containsSide(id string) bool {
	return slices.ContainsFunc(x.effects[id].Moves, func(m Move) bool {
		return documentsSide(m.PositionReason)
	})
}

// Physical corrections leave side entries in the journal at their own dates.
func (x *mountingPlan) physicalEventsAt(part string, at time.Time) []mountEvent {
	var out []mountEvent
	for _, e := range x.events[part] {
		if e.at.Equal(at) && !documentsSide(e.place.reason) {
			out = append(out, e)
		}
	}
	return out
}

func (x *mountingPlan) moveAt(part string, place mountPlace, at time.Time) Move {
	move := place.move(part)
	if IsBikeRemotePosition(place.position) {
		for _, s := range x.spans(part) {
			if s.window().Contains(at) && s.place == place {
				move.RemoteFunctions = s.functions
				break
			}
		}
	}
	if place.free() && slices.ContainsFunc(x.spans(part), func(s mountSpan) bool {
		return s.end.Equal(at) && (s.storage || s.place.position != "" || len(s.sides) > 0)
	}) {
		move.PositionReason = "storage"
	}
	return move
}

// A slot alone cannot identify a shifter. Old attachments may also lack
// both a local slot and a bike position.
func (x *mountingPlan) bikeMount(part string, s mountSpan) bool {
	return s.place.position != "" || s.place.reason != "" || len(s.sides) > 0 ||
		BikePart(sharedCatalog(), x.p.DefinitionAt(Target{PartTarget, part}, s.start)) != ""
}

// Keep the journal order if the installation is corrected to the exact
// instant at which its side was documented.
func (x *mountingPlan) beforeSide(at time.Time, moves []Move) string {
	var first string
	for _, m := range moves {
		if id := x.sideAt(m.PartID, at); id != "" && (first == "" || x.precedes(id, first)) {
			first = id
		}
	}
	return first
}

func (x *mountingPlan) sideAt(part string, at time.Time) string {
	for _, e := range x.events[part] {
		if e.at.Equal(at) && documentsSide(e.place.reason) {
			return e.change
		}
	}
	return ""
}

// precise records only the previously unknown side. Even at the original
// installation instant this must be a separate, cancellable entry ordered
// after the installation. It never gives another part's place away.
func (x *mountingPlan) precise(m Mounting, place mountPlace, spans []mountSpan) error {
	i := slices.IndexFunc(spans, func(s mountSpan) bool { return s.start.Equal(m.Start) })
	if i < 0 || BikeSide(place.position) == "" {
		return errInvalidMounting
	}
	s := &spans[i]
	if !s.place.sameSlot(place) || !s.end.Equal(m.Until) || !s.window().Contains(m.From) ||
		s.place.position != "" || len(s.sides) != 0 || !slices.ContainsFunc(x.recorded[m.PartID], s.equal) {
		return errInvalidMounting
	}
	s.sides = []mountedSide{{m.From, place.position, place.reason}}
	x.replace(m.PartID, spans)
	x.precisions = append(x.precisions, plannedMove{at: m.From, last: true, move: place.move(m.PartID)})
	return nil
}

// A date-only correction keeps the original installation and every dated
// clarification distinct. The latest known side must not leak backwards
// into the interval before the clarification.
func (s mountSpan) corrected(m Mounting, place mountPlace) (mountSpan, error) {
	same := s.place.sameSlot(place)
	switch {
	case len(s.sides) != 0:
		if !same || place.position != "" && place.position != s.sides[len(s.sides)-1].position ||
			place.reason != "" && place.reason != s.place.reason {
			return mountSpan{}, errInvalidMounting
		}
		place = s.place
	case same:
		place.position = cmp.Or(place.position, s.place.position)
		place.reason = cmp.Or(place.reason, s.place.reason)
	}
	// A pair and its replacement can only be stated by one atomic move.
	// Storage describes a removal, not a destination.
	if place.reason != "" && place.reason != "mount" && place.reason != "transfer" {
		return mountSpan{}, errInvalidMounting
	}
	if place.position != "" && place.reason == "" && place != s.place {
		place.reason = "mount"
	}
	return mountSpan{place: place, start: m.From, end: m.Until, exclusive: same && s.exclusive, sides: s.sides, storage: s.storage, functions: s.functions}, nil
}

// checkSides runs after all statements, including changes to neighbours.
// The end is exclusive. A side outside the corrected interval must first
// be redated or cancelled with its journal entry, including any replacement.
func (x *mountingPlan) checkSides() {
	for _, part := range x.touched {
		x.checkReplacement(part)
		for _, s := range x.desired[part] {
			for _, side := range s.sides {
				if s.window().Contains(side.at) {
					continue
				}
				x.findings = append(x.findings, MountingFinding{Code: MountingCovered, PartID: part, Other: part, Start: side.at, OperationID: x.sideAt(part, side.at)})
			}
		}
	}
}

// Moving a replacement earlier can leave the pair entry intact but turn
// the replacement in it into a no-op. Check both sides of the transition,
// even when the entry itself would not change.
func (x *mountingPlan) checkReplacement(part string) {
	for _, e := range x.events[part] {
		if documentsSide(e.place.reason) || !x.containsSide(e.change) {
			continue
		}
		wasBefore, was := stateAt(x.recorded[part], e.at)
		before, after := stateAt(x.desired[part], e.at)
		if wasBefore != before || was != after {
			x.findings = append(x.findings, MountingFinding{Code: MountingWithWork, PartID: part, Other: part, Start: e.at, OperationID: e.change})
		}
	}
}

// An implicit displacement may leave no overlap for the final occupancy
// check to see. Never fall back to a plan that replay has already shown
// would lose or shorten an installation at a bike position.
func (x *mountingPlan) checkUnresolvedPositions(parts []string) {
	slices.Sort(parts)
	for _, part := range parts {
		for _, s := range slices.Concat(x.spans(part), x.recorded[part]) {
			if x.bikeMount(part, s) {
				x.findings = append(x.findings, MountingFinding{Code: MountingCovered, PartID: part, Other: part, Start: s.start, End: s.end})
				break
			}
		}
	}
}
