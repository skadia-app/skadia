package workshop

import (
	"iter"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// BikeSlotOmitted checks the template slot in which the immediate holder
// sits. Its own template does not know which of its slots the outer one hides.
func BikeSlotOmitted(p Projection, parent Target, slot string, at time.Time) bool {
	if parent.Kind != PartTarget || slot == "" {
		return false
	}
	for _, s := range p.Lifecycle.direct[parent.ID] {
		if s.Window().Contains(at) {
			return p.omitsBikeSlot(s, slot, at)
		}
	}
	return false
}

func (p Projection) omitsBikeSlot(s DirectSpan, slot string, at time.Time) bool {
	outer := p.DefinitionAt(directParent(s.ParentID, s.GearID), at)
	position, _ := outer.slot(s.Slot)
	return slices.Contains(position.Omits, slot)
}

type BikeExclusion struct {
	Mount DirectSpan
	Window
}

// BikeOmission reports the first excluded instant of one attachment.
func (p Projection) BikeOmission(d DirectSpan) (time.Time, bool) {
	for _, w := range p.bikeOmissions(d) {
		return w.Start, true
	}
	return time.Time{}, false
}

func (p Projection) bikeOmissions(d DirectSpan) iter.Seq2[DirectSpan, Window] {
	return func(yield func(DirectSpan, Window) bool) {
		if d.ParentID == "" || d.Slot == "" {
			return
		}
		for _, s := range p.Lifecycle.direct[d.ParentID] {
			if !d.Window().Overlaps(s.Window()) {
				continue
			}
			outer := directParent(s.ParentID, s.GearID)
			for w := range p.bikeWindows(outer, d.Window().Clip(s.Window())) {
				if p.omitsBikeSlot(s, d.Slot, w.Start) && !yield(s, w) {
					return
				}
			}
		}
	}
}

// NewBikeOmissions compares all excluded periods of the same two mounts.
// Old entries can predate an exclusion. A clarification leaves them in
// place, but a fresh installation must always satisfy the template.
func (p Projection) NewBikeOmissions(r catalog.Registry, before Projection) []BikeExclusion {
	type pair struct{ child, carrier bikeAttachment }
	prior := map[pair][]Window{}
	old := before.bikeOrigins()
	for _, d := range before.Timeline.Direct {
		for carrier, w := range before.bikeOmissions(d) {
			k := pair{old.attachment(d), old.attachment(carrier)}
			prior[k] = append(prior[k], w)
		}
	}
	var out []BikeExclusion
	origins := p.bikeOrigins()
	for _, d := range p.Timeline.Direct {
		legacy := d.BikePosition == "" || d.ContinuesMount()
		if legacy {
			// A power meter does not claim a bike position of its own.
			// A new mount must still respect the outer template. Preserve
			// existing exclusions on pre-position cranksets during restore.
			if !p.checkUndatedSlot(r, d, before.Definitions == nil) {
				continue
			}
		}
		for carrier, w := range p.bikeOmissions(d) {
			var covered []Window
			if legacy {
				covered = prior[pair{origins.attachment(d), origins.attachment(carrier)}]
			}
			for _, gap := range uncoveredBikeWindows(w, covered) {
				out = append(out, BikeExclusion{d, gap})
			}
		}
	}
	return out
}

func (p Projection) checkUndatedSlot(r catalog.Registry, d DirectSpan, restoring bool) bool {
	if restoring {
		return p.meterOnArm(r, d, d.Start)
	}
	return BikePart(r, p.DefinitionAt(Target{PartTarget, d.PartID}, d.Start)) != "" || p.crankMeter(r, d, d.Start)
}
