package workshop

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// MountPlace is a position that takes a part: on gear, or on an assembly.
type MountPlace struct {
	Holder Target
	// Slot is empty where the holder takes the part without a position.
	Slot   string
	Labels catalog.Labels
	// GearID is the gear the holder belongs to, empty for a stored assembly.
	// GearSlot is the position there that a position in an assembly stands for.
	GearID, GearSlot string
	Side             string
	// Several marks a position that holds more than one part at a time.
	Several bool
	// Unsure lists what the compatibility check could not decide, such as a
	// missing measurement. None of it prevents an installation.
	Unsure []string
	// Editor marks a position that only the workshop can settle, like the
	// side of a lever in a layout of the account.
	Editor      bool
	alternative string
}

// PlaceOccupant is a part that is at a place during the time asked about. Its
// span covers the time there: it is shorter than the mounting if an assembly
// around the place or the part moved, and a part can have several. An unclear
// one has no exact position and may be there or next to it. Its span is empty
// if the records only presume the gear it is on.
type PlaceOccupant struct {
	DirectSpan
	Unclear bool
}

// layout is the recorded layout of an item, or else the one of its type.
func (d AssemblyDefinition) layout(r catalog.Registry) AssemblyDefinition {
	return d.resolve(r).withCatalogLayout(r)
}

func (s DirectSpan) holder() Target { return directParent(s.ParentID, s.GearID) }

// PartMount returns the place a part has today.
func (p Projection) PartMount(part string) (DirectSpan, bool) {
	for _, s := range slices.Backward(p.Lifecycle.direct[part]) {
		if s.End.IsZero() {
			return s, true
		}
	}
	return DirectSpan{}, false
}

// MountPlaces lists every position that takes the part on root and on the
// assemblies that are mounted there today. The technical details are those
// at the given time. It tells where a part fits, not whether it is free there.
func (p Projection) MountPlaces(r catalog.Registry, root Target, part AssemblyDefinition, at time.Time) []MountPlace {
	part = part.resolve(r)
	mounted := map[Target][]string{}
	for _, d := range p.Timeline.Direct {
		if d.End.IsZero() && d.PartID != part.Target.ID {
			mounted[d.holder()] = append(mounted[d.holder()], d.PartID)
		}
	}
	var out []MountPlace
	placed := false
	for holders := []Target{root}; len(holders) > 0; holders = holders[1:] {
		places, known := p.holderPlaces(r, holders[0], part, at)
		out, placed = append(out, places...), placed || known
		for _, id := range slices.Sorted(slices.Values(mounted[holders[0]])) {
			holders = append(holders, Target{PartTarget, id})
		}
	}
	// Records without the assembly in between keep the part on the gear.
	if !placed && root.Kind == GearTarget && BikePart(r, part) == "" && !part.isFill() {
		if unsure, ok := settles(CheckCompatibility(r, p.DefinitionAt(root, at).layout(r), part, "")); ok {
			out = append(out, MountPlace{Holder: root, GearID: root.ID, Unsure: unsure})
		}
	}
	return out
}

// settles separates what prevents an installation from what is only unknown.
func settles(issues []AssemblyIssue) ([]string, bool) {
	var unsure []string
	for _, i := range issues {
		if i.Blocking {
			return nil, false
		}
		unsure = append(unsure, i.Code)
	}
	return unsure, true
}

// holderPlaces also reports whether the holder has positions for the type,
// even if its details exclude them.
func (p Projection) holderPlaces(r catalog.Registry, holder Target, part AssemblyDefinition, at time.Time) ([]MountPlace, bool) {
	recorded := p.DefinitionAt(holder, at).resolve(r)
	layout := recorded.layout(r)
	var out []MountPlace
	add := func(s catalog.WorkshopSlot, unsure []string, sideOpen bool) {
		place := MountPlace{Holder: holder, Slot: s.Key, Labels: s.Labels, Several: TakesSeveral(recorded, part, s.Key),
			Unsure: unsure, alternative: s.Alternative, Editor: sideOpen}
		if p.fitsOutside(r, &place, part, at) {
			if sideOpen {
				place.Side = ""
			}
			out = append(out, place)
		}
	}
	if BikePart(r, part) != "" {
		for _, s := range bikePlaceSlots(r, recorded) {
			if takes, sideOpen := takesBikePart(r, recorded, part, s.Key); takes {
				add(s, nil, sideOpen)
			}
		}
		return out, len(out) > 0
	}
	fitting, _ := layout.fittingSlots(r, part)
	for _, s := range fitting {
		if unsure, ok := settles(CheckCompatibility(r, layout, part, s.Key)); ok {
			add(s, unsure, false)
		}
	}
	if holder.Kind != PartTarget || len(fitting) > 0 || part.isFill() {
		return out, len(fitting) > 0
	}
	// Some types name the parts they sit on instead of a position.
	if d, ok := r.Part(part.TypeKey); ok && slices.ContainsFunc(d.MountsOn, func(key string) bool { return layout.matches(r, key) }) {
		if unsure, ok := settles(CheckCompatibility(r, layout, part, "")); ok {
			add(catalog.WorkshopSlot{}, unsure, false)
		}
		return out, true
	}
	return out, false
}

// takesBikePart also reports whether the side is still open, because the names
// in a layout of the account do not tell it.
func takesBikePart(r catalog.Registry, holder, part AssemblyDefinition, slot string) (takes, sideOpen bool) {
	if _, ok := BikePlace(r, holder, part, slot, ""); ok {
		return true, false
	}
	// A personal layout can take a shifter even where the holder has
	// no standard positions. Only BikePlace can decide which sides fit.
	candidates := standardBikeSlots(r, holder)
	if IsBikeShifter(r, part) {
		candidates = []catalog.WorkshopSlot{{Key: BikeLeft}, {Key: BikeRight}}
	}
	open := slices.ContainsFunc(candidates, func(s catalog.WorkshopSlot) bool {
		_, ok := BikePlace(r, holder, part, slot, s.Key)
		return ok
	})
	return open, open
}

// bikePlaceSlots lists the positions for parts of the shared bike families.
// A layout of the account replaces the standard ones.
func bikePlaceSlots(r catalog.Registry, holder AssemblyDefinition) []catalog.WorkshopSlot {
	if holder.Template != nil && catalog.IsPersonal(holder.Template.Key) {
		return holder.Template.Slots
	}
	return BikeSlots(r, holder)
}

// fitsOutside completes a place with what the holder is mounted on, which can
// rule the part out as well.
func (p Projection) fitsOutside(r catalog.Registry, place *MountPlace, part AssemblyDefinition, at time.Time) bool {
	if place.Holder.Kind == GearTarget {
		place.GearID, place.Side = place.Holder.ID, SlotSide(place.Slot)
		return true
	}
	up, mounted := p.PartMount(place.Holder.ID)
	if mounted {
		outer := p.DefinitionAt(up.holder(), at).layout(r)
		if s, ok := outer.slot(up.Slot); ok && slices.Contains(s.Omits, place.Slot) {
			return false
		}
		if position := outer.projects(up.Slot, place.Slot); position != "" {
			if _, ok := outer.slot(position); ok {
				unsure, ok := settles(CheckCompatibility(r, outer, part, position))
				if !ok {
					return false
				}
				for _, code := range unsure {
					if !slices.Contains(place.Unsure, code) {
						place.Unsure = append(place.Unsure, code)
					}
				}
			}
			place.GearSlot = position
		}
	}
	place.Side = cmp.Or(SlotSide(place.Slot), SlotSide(place.GearSlot), SlotSide(up.Slot))
	if place.GearID = p.root(place.Holder); place.GearID == "" {
		return true
	}
	return outerGearIssue(r, p.DefinitionAt(Target{GearTarget, place.GearID}, at).resolve(r), part) == ""
}

// root is the gear an item is on today.
func (p Projection) root(t Target) string {
	for t.Kind == PartTarget {
		up, ok := p.PartMount(t.ID)
		if !ok {
			return ""
		}
		t = up.holder()
	}
	return t.ID
}

// SlotSide reads the side a position of the catalog names.
func SlotSide(slot string) string {
	switch {
	case PartSide(slot) != "":
		return PartSide(slot)
	case slot == BikeRemoteLeft:
		return "left"
	case slot == BikeRemoteRight:
		return "right"
	case strings.HasSuffix(slot, "_front"):
		return "front"
	case strings.HasSuffix(slot, "_rear"):
		return "rear"
	}
	return ""
}

// placeClaim is a position that a mounting takes for a time: the one it
// names and, inside an assembly, the one on the outer item that stands for it.
type placeClaim struct {
	holder Target
	slot   string
	window Window
}

func (p Projection) placeClaims(r catalog.Registry, d DirectSpan) []placeClaim {
	out := []placeClaim{{d.holder(), d.Slot, d.Window()}}
	if d.ParentID == "" {
		return out
	}
	for _, up := range p.Lifecycle.direct[d.ParentID] {
		if !up.Window().Overlaps(d.Window()) {
			continue
		}
		w := d.Window().Clip(up.Window())
		if position := p.DefinitionAt(up.holder(), w.Start).layout(r).projects(up.Slot, d.Slot); position != "" {
			out = append(out, placeClaim{up.holder(), position, w})
		}
	}
	return out
}

// PlaceOf returns the place a mounting has in the layout of its holder.
func (p Projection) PlaceOf(r catalog.Registry, d DirectSpan) MountPlace {
	recorded := p.DefinitionAt(d.holder(), d.Start).resolve(r)
	s, _ := recorded.layout(r).slot(d.Slot)
	return MountPlace{Holder: d.holder(), Slot: d.Slot, GearID: p.root(d.holder()), alternative: s.Alternative,
		Several: TakesSeveral(recorded, p.DefinitionAt(Target{PartTarget, d.PartID}, d.Start).resolve(r), d.Slot)}
}

// PlaceOccupants lists the parts that are at a place at any time since from,
// other than the part itself. Also a related part without an exact position
// counts if it was on an item the place was on since then, at whatever time
// each: nothing proves that it is somewhere else.
func (p Projection) PlaceOccupants(r catalog.Registry, place MountPlace, part AssemblyDefinition, from time.Time) []PlaceOccupant {
	part = part.resolve(r)
	own := DirectSpan{PartID: part.Target.ID, Slot: place.Slot, Start: from}
	if place.Holder.Kind == PartTarget {
		own.ParentID = place.Holder.ID
	} else {
		own.GearID = place.Holder.ID
	}
	if BikePositionFamily(place.Slot) != "" {
		own.BikePosition = place.Slot
	}
	claims := p.placeClaims(r, own)
	spots := p.possibleSpots(r, own, part, from)
	// A belt would be in the way of a chain although it has a place of its own.
	var types []string
	spots[0].names, types = p.DefinitionAt(place.Holder, from).layout(r).withAlternatives(spots[0].names)
	related := func(b AssemblyDefinition) bool {
		return TypesFit(r, part, b) || BikePart(r, part) != "" && BikePart(r, part) == BikePart(r, b) ||
			slices.ContainsFunc(types, func(key string) bool { return b.matches(r, key) })
	}
	var out []PlaceOccupant
	for _, d := range p.Timeline.Direct {
		if d.PartID == own.PartID || !d.Window().Overlaps(own.Window()) || p.takes(r, d, own, place, claims, &out) || place.Several {
			continue
		}
		def := p.DefinitionAt(Target{PartTarget, d.PartID}, laterOf(from, d.Start)).resolve(r)
		if related(def) && spotsMeet(spots, p.possibleSpots(r, d, def, from)) {
			out = append(out, PlaceOccupant{DirectSpan: d, Unclear: true})
		}
	}
	if place.Several {
		return out
	}
	var presumed []string
	for t, def := range p.Definitions {
		if def = def.resolve(r); t.Kind != PartTarget || t == part.Target || !related(def) {
			continue
		}
		for _, gear := range p.presumedOn(t, from) {
			if spotsMeet(spots, p.possibleSpots(r, DirectSpan{PartID: t.ID, GearID: gear, Start: from}, def, from)) {
				presumed = append(presumed, t.ID)
				break
			}
		}
	}
	slices.Sort(presumed)
	for _, id := range presumed {
		out = append(out, PlaceOccupant{PartID: id, Unclear: true})
	}
	return out
}

// presumedOn lists the gear the records presume a part to be on since an
// instant, without a mounting that proves it.
func (p Projection) presumedOn(t Target, from time.Time) []string {
	var out []string
	look := func(at time.Time) {
		if gear := p.Lifecycle.At(t, at).PresumedGearID; gear != "" && !slices.Contains(out, gear) {
			out = append(out, gear)
		}
	}
	look(from)
	for _, c := range p.Statuses {
		if c.Target == t && c.At.After(from) {
			look(c.At)
		}
	}
	look(latest)
	return out
}

// latest is after everything recorded.
var latest = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// takes adds the times at which the mounting d is at the place itself, or at
// one that excludes it, like the belt where a chain goes.
func (p Projection) takes(r catalog.Registry, d, own DirectSpan, place MountPlace, claims []placeClaim, out *[]PlaceOccupant) bool {
	if place.Slot == "" {
		return false
	}
	var there []Window
	if place.alternative != "" && d.holder() == place.Holder && d.Slot != place.Slot {
		if s, ok := p.DefinitionAt(place.Holder, d.Start).layout(r).slot(d.Slot); ok && s.Alternative == place.alternative {
			there = append(there, d.Window())
		}
	}
	for _, a := range p.placeClaims(r, d) {
		for _, b := range claims {
			if a.slot != "" && a.holder == b.holder && a.slot == b.slot && a.window.Overlaps(b.window) {
				there = append(there, shared(a.window, b.window, own.Start))
			}
		}
	}
	// A crankset in the frame and one on the bike itself are the same place.
	if position := BikePositionFamily(place.Slot); position != "" && position != BikeRemote && d.BikePosition == place.Slot {
		there = append(there, p.sameGear(d, own)...)
	}
	for _, w := range joined(there) {
		at := d
		if w.Start.After(at.Start) {
			at.Start, at.continuedFrom = w.Start, time.Time{}
		}
		at.End = w.End
		*out = append(*out, PlaceOccupant{DirectSpan: at})
	}
	return len(there) > 0
}

// shared returns the part of a that lies in b. What began before the time
// asked about keeps its real start.
func shared(a, b Window, from time.Time) Window {
	if b.Start.Equal(from) {
		b.Start = time.Time{}
	}
	return b.Clip(a)
}

// joined merges windows that overlap or touch.
func joined(list []Window) []Window {
	slices.SortFunc(list, func(a, b Window) int { return a.Start.Compare(b.Start) })
	var out []Window
	for _, w := range list {
		if n := len(out); n > 0 && (out[n-1].End.IsZero() || !w.Start.After(out[n-1].End)) {
			if last := &out[n-1]; w.End.IsZero() || !last.End.IsZero() && w.End.After(last.End) {
				last.End = w.End
			}
			continue
		}
		out = append(out, w)
	}
	return out
}

// TypesFit reports whether one type is the other or a kind of it.
func TypesFit(r catalog.Registry, a, b AssemblyDefinition) bool {
	return a.matches(r, b.TypeKey) || b.matches(r, a.TypeKey)
}

// sameGear returns the times of a mounting at which both are on one gear.
func (p Projection) sameGear(a, b DirectSpan) []Window {
	windows := func(d DirectSpan) map[string][]Window {
		if d.GearID != "" {
			return map[string][]Window{d.GearID: {d.Window()}}
		}
		out := map[string][]Window{}
		for _, s := range p.Timeline.Effective {
			if s.PartID == d.ParentID && s.Window().Overlaps(d.Window()) {
				out[s.GearID] = append(out[s.GearID], s.Window().Clip(d.Window()))
			}
		}
		return out
	}
	var out []Window
	other := windows(b)
	for gear, list := range windows(a) {
		for _, w := range list {
			for _, o := range other[gear] {
				if w.Overlaps(o) {
					out = append(out, shared(w, o, b.Start))
				}
			}
		}
	}
	return out
}

// SamePlace reports whether two parts would be at one position that holds
// only one of them.
func (m MountPlace) SamePlace(o MountPlace) bool {
	if m.Several && o.Several || m.Slot == "" || o.Slot == "" {
		return false
	}
	if m.Holder == o.Holder {
		return m.Slot == o.Slot || m.alternative != "" && m.alternative == o.alternative
	}
	return m.GearID != "" && m.GearID == o.GearID && m.gearPosition() != "" && m.gearPosition() == o.gearPosition()
}

func (m MountPlace) gearPosition() string {
	if m.Holder.Kind == GearTarget || BikePositionFamily(m.Slot) != "" && !IsBikeArmPosition(m.Slot) {
		return m.Slot
	}
	return m.GearSlot
}

// AffectedFill is material in the assembly it belongs to.
type AffectedFill struct{ PartID, ParentID string }

// AffectedFills lists the fills that taking a part off would touch: its own
// assembly holds them only as long as the part closes it.
func (p Projection) AffectedFills(r catalog.Registry, part string, at time.Time) []AffectedFill {
	mounts := p.Lifecycle.direct[part]
	i := slices.IndexFunc(mounts, func(s DirectSpan) bool { return s.Window().Contains(at) })
	if i < 0 || mounts[i].ParentID == "" {
		return nil
	}
	own := mounts[i]
	layout := p.DefinitionAt(own.holder(), at).layout(r)
	var out []AffectedFill
	for _, d := range p.Timeline.Direct {
		if d.ParentID != own.ParentID || !d.Window().Contains(at) || !p.DefinitionAt(Target{PartTarget, d.PartID}, at).resolve(r).isFill() {
			continue
		}
		if s, ok := layout.slot(d.Slot); ok && slices.Contains(s.RequiresClosed, own.Slot) {
			out = append(out, AffectedFill{d.PartID, d.ParentID})
		}
	}
	return out
}
