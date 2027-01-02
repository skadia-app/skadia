package workshop

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// possibleSpot is where a mounting can have been on one item: at one of the
// named positions, or anywhere. Without either, it was on the item in a spot
// that has no name there, like a hub inside a wheel on the bike.
type possibleSpot struct {
	holder   Target
	names    []string
	anywhere bool
	// exact says that the records name the position without a doubt.
	exact bool
	// side is the one the part is made for, if it has one.
	side string
}

// possibleSpots lists all items a mounting was on since an instant, directly
// or inside an assembly, with the positions it can have had there. It leaves
// out when that was: what is listed for two parts may not have coincided, but
// whatever coincided is listed for both.
func (p Projection) possibleSpots(r catalog.Registry, d DirectSpan, part AssemblyDefinition, from time.Time) []possibleSpot {
	layout := p.DefinitionAt(d.holder(), laterOf(from, d.Start)).layout(r)
	spot := possibleSpot{holder: d.holder(), side: legacySide(part)}
	_, known := layout.slot(d.Slot)
	shared := BikePart(r, part) != ""
	switch {
	case d.BikePosition != "":
		spot.names, spot.exact = []string{d.Slot, d.BikePosition}, true
	case shared:
		spot.anywhere = true
	case known:
		spot.names, spot.exact = []string{d.Slot}, true
	default:
		spot.names = layout.positionsFor(r, part, spot.side)
		spot.anywhere = len(spot.names) == 0
	}
	out := []possibleSpot{spot}
	path := []Target{{PartTarget, d.PartID}}
	var climb func(possibleSpot)
	climb = func(inner possibleSpot) {
		if inner.holder.Kind != PartTarget || slices.Contains(path, inner.holder) {
			return
		}
		path = append(path, inner.holder)
		for _, up := range p.Lifecycle.direct[inner.holder.ID] {
			if !up.End.IsZero() && !up.End.After(from) {
				continue
			}
			outer := possibleSpot{holder: up.holder(), side: inner.side, exact: inner.exact}
			if shared {
				// The families of shared positions have one name on the whole bike.
				outer.names, outer.anywhere = inner.names, inner.anywhere
			} else {
				p.projectSpot(r, up, inner, &outer, laterOf(from, up.Start))
			}
			out = append(out, outer)
			climb(outer)
		}
		path = path[:len(path)-1]
	}
	climb(spot)
	return out
}

// projectSpot names the positions on the outer item that stand for those in
// an assembly mounted there.
func (p Projection) projectSpot(r catalog.Registry, up DirectSpan, inner possibleSpot, outer *possibleSpot, at time.Time) {
	layout := p.DefinitionAt(up.holder(), at).layout(r)
	slots := []string{up.Slot}
	if _, known := layout.slot(up.Slot); !known {
		assembly := p.DefinitionAt(Target{PartTarget, up.PartID}, at).resolve(r)
		slots = layout.positionsFor(r, assembly, legacySide(assembly))
		outer.exact, outer.anywhere = false, len(slots) == 0
	}
	for _, slot := range slots {
		for _, name := range inner.names {
			if position := layout.projects(slot, name); position != "" {
				outer.names = append(outer.names, position)
			}
		}
	}
}

// positionsFor lists the positions that take the part, on its side if it has one.
func (d AssemblyDefinition) positionsFor(r catalog.Registry, part AssemblyDefinition, side string) []string {
	fitting, _ := d.fittingSlots(r, part)
	var out []string
	for _, s := range fitting {
		if onSide(s.Key, side) {
			out = append(out, s.Key)
		}
	}
	return out
}

// withAlternatives adds the positions that exclude the given ones, and lists
// the part types of all of them.
func (d AssemblyDefinition) withAlternatives(slots []string) (names, types []string) {
	names = slices.Clone(slots)
	for _, name := range slots {
		own, known := d.slot(name)
		if !known {
			continue
		}
		for _, s := range d.Template.Slots {
			if s.Key != name && (own.Alternative == "" || s.Alternative != own.Alternative) {
				continue
			}
			types = append(types, s.ComponentType)
			if !slices.Contains(names, s.Key) {
				names = append(names, s.Key)
			}
		}
	}
	return names, types
}

func onSide(slot, side string) bool {
	own := SlotSide(slot)
	return side == "" || own == "" || own == side
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// meets reports whether two mountings can have been in the same place. Two
// exact ones are compared by time instead.
func (s possibleSpot) meets(o possibleSpot) bool {
	if s.holder != o.holder || s.exact && o.exact {
		return false
	}
	return s.covers(o) || o.covers(s) || slices.ContainsFunc(s.names, func(name string) bool { return slices.Contains(o.names, name) })
}

// covers reports whether a mounting without any named position can have been
// where the other one was.
func (s possibleSpot) covers(o possibleSpot) bool {
	return s.anywhere && (len(o.names) == 0 || slices.ContainsFunc(o.names, func(name string) bool { return onSide(name, s.side) }))
}

func spotsMeet(a, b []possibleSpot) bool {
	return slices.ContainsFunc(a, func(s possibleSpot) bool { return slices.ContainsFunc(b, s.meets) })
}
