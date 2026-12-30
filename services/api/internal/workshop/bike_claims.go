package workshop

import (
	"cmp"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// BikeConflict names the actual occupants, even where an assembly brought
// one of them to the bike. The overlap is limited to that particular holder.
type BikeConflict struct {
	Holder        Target
	First, Second DirectSpan
	Window
}

type bikeClaim struct {
	DirectSpan
	attachment bikeAttachment
	position   string
	window     Window
}

type bikeSeat struct {
	holder Target
	family string
}

// bikeClaims splits only at relevant boundaries. A local claim survives a
// trip to storage; the additional claim at the gear lasts only while the
// complete chain of attachments is in place.
func (p Projection) bikeClaims(r catalog.Registry) map[bikeSeat][]bikeClaim {
	byPart := p.bikeVisits()
	origins := p.bikeOrigins()
	out := map[bikeSeat][]bikeClaim{}
	for _, d := range p.Timeline.Direct {
		for w := range p.bikeWindows(Target{PartTarget, d.PartID}, d.Window()) {
			p.addBikeClaim(r, out, byPart, origins, d, w)
		}
	}
	return out
}

type bikeOverlap struct {
	seat          bikeSeat
	first, second bikeAttachment
}

func (p Projection) bikeOverlaps(r catalog.Registry) map[bikeOverlap][]BikeConflict {
	out := map[bikeOverlap][]BikeConflict{}
	for seat, claims := range p.bikeClaims(r) {
		slices.SortFunc(claims, func(a, b bikeClaim) int {
			return cmp.Or(a.window.Start.Compare(b.window.Start), cmp.Compare(a.PartID, b.PartID))
		})
		for i, a := range claims {
			for _, b := range claims[i+1:] {
				if !a.window.Overlaps(b.window) {
					break
				}
				if a.PartID == b.PartID || a.position != b.position && a.position != BikeShifter && b.position != BikeShifter {
					continue
				}
				key := bikeOverlap{seat, a.attachment, b.attachment}
				if a.PartID > b.PartID {
					key.first, key.second = key.second, key.first
				}
				out[key] = append(out[key], BikeConflict{seat.holder, a.DirectSpan, b.DirectSpan, a.window.Clip(b.window)})
			}
		}
	}
	return out
}

// Keep existing overlaps, including two unclassified old levers. A change
// elsewhere cannot reopen those decisions. A longer overlap is a new one.
func BikeConflicts(r catalog.Registry, before, after Projection) []BikeConflict {
	proposed := after.bikeOverlaps(r)
	if len(proposed) == 0 {
		return nil
	}
	prior := before.bikeOverlaps(r)
	var out []BikeConflict
	for k, conflicts := range proposed {
		for _, c := range conflicts {
			var covered []Window
			for _, old := range prior[k] {
				// Explicitly choosing the same side creates a new conflict.
				if c.First.BikePosition != "" && c.First.BikePosition == c.Second.BikePosition &&
					(old.First.BikePosition != c.First.BikePosition || old.Second.BikePosition != c.Second.BikePosition) {
					continue
				}
				covered = append(covered, old.Window)
			}
			for _, gap := range uncoveredBikeWindows(c.Window, covered) {
				c.Window = gap
				out = append(out, c)
			}
		}
	}
	slices.SortFunc(out, func(a, b BikeConflict) int {
		return cmp.Or(a.Start.Compare(b.Start), compareTargets(a.Holder, b.Holder), cmp.Compare(a.First.PartID, b.First.PartID), cmp.Compare(a.Second.PartID, b.Second.PartID))
	})
	return out
}

// NewBikeDisplacements catches a local exclusive slot which already ended
// the previous attachment during replay. Such a loss is invisible to a
// comparison of simultaneous claims, notably for backdated changes.
func (p Projection) NewBikeDisplacements(r catalog.Registry, before Projection) []BikeConflict {
	if len(p.Assembly.displaced) == 0 {
		return nil
	}
	changes := map[string]Change{}
	for _, c := range p.Changes {
		changes[c.ID] = c
	}
	original := p.originalBikeMounts(before)
	origins := p.bikeOrigins()
	var out []BikeConflict
	for _, d := range p.Assembly.displaced {
		c := changes[d.change]
		if len(d.claimant) == 0 || slices.ContainsFunc(before.Assembly.displaced, func(old displacement) bool {
			return old.change == d.change && old.part == d.part && slices.Equal(old.claimant, d.claimant)
		}) {
			continue
		}
		a, b := p.displacedOccupants(d, c)
		if a.PartID == "" || b.PartID == "" {
			continue
		}
		if a.BikePosition == "" && b.BikePosition == "" &&
			BikePart(r, p.DefinitionAt(Target{PartTarget, a.PartID}, c.At)) == "" &&
			BikePart(r, p.DefinitionAt(Target{PartTarget, b.PartID}, c.At)) == "" &&
			!p.crankMeter(r, a, c.At) && !p.crankMeter(r, b, c.At) {
			continue
		}
		// Replay has already truncated a. Intersect the claimant's
		// interval with the original physical mount, even on a gear
		// whose ID changed in a merge.
		w := Window{Start: c.At, End: b.End}
		if old, ok := original[origins.attachment(a)]; ok && old.Contains(c.At) {
			w = w.Clip(old)
		}
		out = append(out, BikeConflict{directParent(a.ParentID, a.GearID), a, b, w})
	}
	return out
}

// Preserve the end of the last section of each physical installation.
// A merge or conversion can rename both the part and its holder.
func (p Projection) originalBikeMounts(before Projection) map[bikeAttachment]Window {
	origins := before.bikeOrigins()
	out := make(map[bikeAttachment]Window)
	for _, d := range before.Timeline.Direct {
		k := origins.attachment(d)
		k.part = p.current(Target{PartTarget, k.part}).ID
		k.holder = p.holder(k.holder)
		out[k] = Window{d.MountedSince(), d.End}
	}
	return out
}

func (p Projection) addBikeClaim(r catalog.Registry, out map[bikeSeat][]bikeClaim, byPart map[string][]Span, origins bikeOrigins, d DirectSpan, w Window) {
	family := BikePart(r, p.DefinitionAt(Target{PartTarget, d.PartID}, w.Start))
	// Remotes share a side. Only the local template can limit their
	// number, and replay checks that slot independently.
	if family == "" || family == BikeRemote {
		return
	}
	c := bikeClaim{d, origins.attachment(d), cmp.Or(d.BikePosition, family), w}
	key := bikeSeat{directParent(d.ParentID, d.GearID), family}
	out[key] = append(out[key], c)
	if d.ParentID == "" {
		return
	}
	spans := byPart[d.ParentID]
	if len(spans) == 0 {
		// A partial timeline may contain only the child's gear history.
		spans = byPart[d.PartID]
	}
	i, _ := slices.BinarySearchFunc(spans, w.Start, func(s Span, at time.Time) int {
		if !s.End.IsZero() && !s.End.After(at) {
			return -1
		}
		return 1
	})
	for _, s := range spans[i:] {
		if !w.Overlaps(s.Window()) {
			break
		}
		c.window = w.Clip(s.Window())
		c.attachment.carrier = origins.arrival(p.Lifecycle, d.ParentID, s.Start)
		key.holder = Target{GearTarget, s.GearID}
		out[key] = append(out[key], c)
	}
}

func (p Projection) displacedOccupants(d displacement, c Change) (DirectSpan, DirectSpan) {
	var a, b DirectSpan
	for _, s := range p.Lifecycle.direct[d.part] {
		if s.End.Equal(c.At) && s.EndOrder == c.Order {
			a = s
			break
		}
	}
	for _, s := range p.Lifecycle.direct[d.claimant[0]] {
		if s.ContainsOrder(c.At, c.Order) {
			b = s
			break
		}
	}
	return a, b
}

// A restored history has no pre-import projection to compare against.
// Legacy claims may overlap, but two confirmed occupants never share a seat.
func (p Projection) HasDuplicateBikePositions(r catalog.Registry) bool {
	confirmed := func(c BikeConflict) bool {
		return c.First.BikePosition != "" && c.Second.BikePosition != ""
	}
	for _, claims := range p.bikeOverlaps(r) {
		if slices.ContainsFunc(claims, confirmed) {
			return true
		}
	}
	// Exclusive slots have already evicted their first occupant.
	// Explicit removals never appear in the displacement log.
	return slices.ContainsFunc(p.NewBikeDisplacements(r, Projection{}), func(c BikeConflict) bool {
		return confirmed(c) || p.meterOnArm(r, c.First, c.Start) || p.meterOnArm(r, c.Second, c.Start)
	})
}
