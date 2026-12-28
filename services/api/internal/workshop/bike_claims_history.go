package workshop

import (
	"cmp"
	"iter"
	"sort"
	"time"
)

// The journal entry identifies an installation even after several date
// corrections. Timelines without a journal only have the original instant.
type bikeOrigin struct {
	change string
	at     time.Time
}

type bikeOrigins map[partInstant]bikeOrigin

func (p Projection) bikeOrigins() bikeOrigins {
	type boundary struct {
		at    time.Time
		order int64
	}
	changes := make(map[boundary]string, len(p.Changes))
	for _, c := range p.Changes {
		changes[boundary{c.At, c.Order}] = p.journal.roots.root(c.ID)
	}
	origins := bikeOrigins{}
	for _, d := range p.Timeline.Direct {
		// At a shared instant keep the last installation, including one
		// whose very first section is closed by a clarification immediately.
		if !d.ContinuesMount() {
			if id := changes[boundary{d.Start, d.StartOrder}]; id != "" {
				origins[partInstant{d.PartID, d.Start}] = bikeOrigin{change: id}
			}
		}
	}
	return origins
}

type bikeAttachment struct {
	part           string
	holder         Target
	slot           string
	mount, carrier bikeOrigin
}

func (o bikeOrigins) attachment(d DirectSpan) bikeAttachment {
	at := d.MountedSince()
	origin := cmp.Or(o[partInstant{d.PartID, at}], bikeOrigin{at: at})
	return bikeAttachment{part: d.PartID, holder: directParent(d.ParentID, d.GearID), slot: d.Slot, mount: origin}
}

// Gear occupancy follows the carrier's uninterrupted stay on that gear.
// A change of projected position alone does not interrupt this stay.
func (p Projection) bikeVisits() map[string][]Span {
	out := map[string][]Span{}
	for _, s := range p.Timeline.Effective {
		prev := out[s.PartID]
		if n := len(prev); n > 0 && prev[n-1].GearID == s.GearID && prev[n-1].End.Equal(s.Start) {
			prev[n-1].End = s.End
			continue
		}
		out[s.PartID] = append(prev, s)
	}
	return out
}

// Find the edge that connected the carrier to the bike. It can be a
// grandparent mount while the part and its own carrier both stay put.
func (o bikeOrigins) arrival(l Lifecycle, parent string, at time.Time) bikeOrigin {
	for parent != "" {
		if origin, ok := o[partInstant{parent, at}]; ok {
			return origin
		}
		spans := l.direct[parent]
		i := sort.Search(len(spans), func(i int) bool { return spans[i].Start.After(at) })
		if i == 0 || !spans[i-1].Window().Contains(at) {
			break
		}
		parent = spans[i-1].ParentID
	}
	return bikeOrigin{at: at}
}

// Both overlaps and template exclusions are half-open intervals. Subtract
// the ordered prior intervals, including gaps and an open final interval.
func uncoveredBikeWindows(w Window, prior []Window) []Window {
	var gaps []Window
	for _, old := range prior {
		if !w.Overlaps(old) {
			continue
		}
		if w.Start.Before(old.Start) {
			gaps = append(gaps, Window{w.Start, old.Start})
		}
		if old.End.IsZero() || !w.End.IsZero() && !old.End.Before(w.End) {
			return gaps
		}
		w.Start = old.End
	}
	return append(gaps, w)
}

// A type edit and a template edit both take effect for the entire interval
// until the next version. Only the final state at an instant is observable.
func (p Projection) bikeWindows(target Target, w Window) iter.Seq[Window] {
	return func(yield func(Window) bool) {
		if w.empty() {
			return
		}
		for _, v := range p.versions[target] {
			if v.at.After(w.Start) && w.Contains(v.at) {
				if !yield(Window{w.Start, v.at}) {
					return
				}
				w.Start = v.at
			}
		}
		yield(w)
	}
}
