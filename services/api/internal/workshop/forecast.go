package workshop

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// ActiveSpan records a proven active gear interval [Start, End). A zero End
// means active until further notice. Unproven periods must be omitted.
type ActiveSpan struct {
	GearID string    `json:"gearId"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end,omitzero"`
}

// ActiveSpans lists the proven active periods of each gear. The takeover
// knows only that legacy gear was active at that instant, yet the
// activities recorded with it before prove it in use since the first of
// them: that period extends back to it. A dated status before the
// takeover takes precedence.
func (x UsageIndex) ActiveSpans(p Projection) []ActiveSpan {
	legacy := map[string]bool{}
	if p.Legacy != nil {
		for _, s := range p.Legacy.Statuses {
			if s.Target.Kind == GearTarget && s.State == StatusActive && s.Source == "takeover" && s.At.Equal(p.Legacy.At) {
				legacy[s.Target.ID] = true
			}
		}
	}
	var active []ActiveSpan
	for id, spans := range p.Lifecycle.active {
		for i, span := range spans {
			a := ActiveSpan{GearID: id, Start: span.Start, End: span.End}
			if i == 0 && legacy[id] && span.Start.Equal(p.Legacy.At) {
				for _, u := range x.byTarget[Target{GearTarget, id}] {
					if u.StartedAt.Before(a.Start) {
						a.Start = u.StartedAt
					}
				}
			}
			active = append(active, a)
		}
	}
	return active
}

// Intersect effective mounts with active periods once per snapshot. This also
// handles transfers between gear items during the observation window.
func eligibleSpans(active []ActiveSpan, mounts []Span) (map[Target][]ActiveSpan, error) {
	out := make(map[Target][]ActiveSpan)
	for _, a := range active {
		if a.GearID == "" || a.Start.IsZero() || (!a.End.IsZero() && !a.End.After(a.Start)) {
			return nil, fmt.Errorf("invalid active interval")
		}
		t := Target{GearTarget, a.GearID}
		out[t] = append(out[t], a)
	}
	for t, spans := range out {
		if err := orderActive(spans); err != nil {
			return nil, fmt.Errorf("gear %s: %w", t.ID, err)
		}
	}
	for _, m := range mounts {
		if m.GearID == "" || m.PartID == "" || m.Start.IsZero() || (!m.End.IsZero() && !m.End.After(m.Start)) {
			return nil, fmt.Errorf("invalid forecast mount")
		}
		spans := out[Target{GearTarget, m.GearID}]
		t := Target{PartTarget, m.PartID}
		for _, s := range spans[firstActive(spans, m.Start):] {
			if !m.End.IsZero() && !s.Start.Before(m.End) {
				break
			}
			w := m.Window().Clip(Window{s.Start, s.End})
			out[t] = append(out[t], ActiveSpan{s.GearID, w.Start, w.End})
		}
	}
	for t, spans := range out {
		if t.Kind != PartTarget {
			continue
		}
		if err := orderActive(spans); err != nil {
			return nil, fmt.Errorf("part %s: %w", t.ID, err)
		}
	}
	return out, nil
}

func orderActive(spans []ActiveSpan) error {
	slices.SortFunc(spans, func(a, b ActiveSpan) int { return a.Start.Compare(b.Start) })
	for i := 1; i < len(spans); i++ {
		if spans[i-1].End.IsZero() || spans[i-1].End.After(spans[i].Start) {
			return fmt.Errorf("overlapping active intervals")
		}
	}
	return nil
}

func firstActive(spans []ActiveSpan, at time.Time) int {
	return sort.Search(len(spans), func(i int) bool { return spans[i].End.IsZero() || spans[i].End.After(at) })
}
