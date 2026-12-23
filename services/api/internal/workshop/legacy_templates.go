package workshop

import (
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// LegacyTemplate records a layout the takeover applied to a legacy entry
// that had none.
type LegacyTemplate struct {
	Target Target `json:"target"`
	Key    string `json:"key"`
}

// unfitParts names the parts reviewUnfitPlaces reported.
func (t *Takeover) unfitParts() map[string]bool {
	out := map[string]bool{}
	for _, c := range t.Conflicts {
		if c.Code == LegacyUnfitPlace {
			out[c.Target.ID] = true
		}
	}
	return out
}

// InferLegacyTemplates gives a legacy part, and a gear with a rotation, the
// layout of its type when the catalog has exactly one for it. Every
// current child of a part needs a slot in it; gear takes any child of a
// known type, as children without a slot stay where they are. A recorded
// slot must exist in the layout and take the child. Legacy entries carry no layout, so without
// one a wheel cannot take part in assembly work such as renewing a fill,
// and a rotation has no position. Other gear keeps its free layout, so
// that its recorded slots stay valid. Definitions are updated in place.
func InferLegacyTemplates(registry catalog.Registry, definitions map[Target]AssemblyDefinition, items []LegacyItem, rotations []LegacyRotation) []LegacyTemplate {
	rotating := map[Target]bool{}
	for _, g := range rotations {
		rotating[Target{GearTarget, g.GearID}] = true
	}
	slots := map[Target]string{}
	children := map[Target][]Target{}
	for _, item := range items {
		slots[item.Target] = item.Slot
		if item.Target.Kind != PartTarget || item.State == "retired" || !item.RemovedAt.IsZero() {
			continue
		}
		switch {
		case item.ParentID != "":
			parent := Target{PartTarget, item.ParentID}
			children[parent] = append(children[parent], item.Target)
		case item.GearID != "":
			gear := Target{GearTarget, item.GearID}
			children[gear] = append(children[gear], item.Target)
		}
	}
	keys := slices.SortedFunc(maps.Keys(definitions), compareTargets)
	var out []LegacyTemplate
	for _, target := range keys {
		d := definitions[target]
		if d.Template != nil || target.Kind == PartTarget && d.Defaults == nil || target.Kind == GearTarget && !rotating[target] {
			continue
		}
		t, ok := catalogLayout(registry, d)
		if !ok {
			continue
		}
		fits := true
		for _, child := range children[target] {
			c, ok := definitions[child]
			slot, known := t.Slot(slots[child])
			if !ok || c.Defaults == nil || slots[child] != "" && (!known || !c.matches(registry, slot.ComponentType)) {
				fits = false
				break
			}
			if fitting, _ := (AssemblyDefinition{Template: &t}).fittingSlots(registry, c); target.Kind == PartTarget && len(fitting) == 0 {
				fits = false
				break
			}
		}
		if !fits {
			continue
		}
		d.Template = &t
		definitions[target] = d
		out = append(out, LegacyTemplate{Target: target, Key: t.Key})
	}
	return out
}

// catalogLayout is the one layout the catalog has for a type, if there is
// exactly one. Layouts the account added are further choices: they do not
// make the shared layout of a type ambiguous, and one of them only counts for
// a type without a shared layout.
func catalogLayout(registry catalog.Registry, d AssemblyDefinition) (catalog.WorkshopTemplate, bool) {
	var match, personal []catalog.WorkshopTemplate
	for _, t := range registry.Templates {
		if d.Target.Kind == GearTarget && t.GearType != "" && d.matches(registry, t.GearType) ||
			d.Target.Kind == PartTarget && t.ComponentType != "" && d.matches(registry, t.ComponentType) {
			if catalog.IsPersonal(t.Key) {
				personal = append(personal, t)
			} else {
				match = append(match, t)
			}
		}
	}
	if len(match) == 0 {
		match = personal
	}
	if len(match) != 1 {
		return catalog.WorkshopTemplate{}, false
	}
	return match[0], true
}

// withCatalogLayout lets gear without a recorded layout, such as gear from
// before the takeover, offer the positions of its type. The recorded
// definition stays as it is, and so do mounts outside these positions.
func (d AssemblyDefinition) withCatalogLayout(registry catalog.Registry) AssemblyDefinition {
	if d.Template == nil {
		if t, ok := catalogLayout(registry, d); ok {
			d.Template = &t
		}
	}
	return d
}

// legacySides maps the legacy part types that name their side to it. The
// legacy catalog offered a front and a rear tyre type before parts had
// positions; such a type is recorded evidence, unlike the part's name.
var legacySides = map[string]string{"bike.front_tire": "front", "bike.rear_tire": "rear"}

// legacySide is the side a legacy part records for itself: its position
// attribute, or else a type that names the side.
func legacySide(d AssemblyDefinition) string {
	for _, key := range []string{"position.front_rear", "position"} {
		if v := d.Options[key]; v == "front" || v == "rear" {
			return v
		}
	}
	for _, key := range d.TypePath {
		if side := legacySides[key]; side != "" {
			return side
		}
	}
	return ""
}

// PlaceLegacyChildren gives each child of an entry with an inferred layout
// the position the evidence decides: the only position of the layout for
// its type, or, of a front and a rear position, the side the part records.
// A position the takeover or a rotation already set stays. Positions that
// two parts would hold at the same time stay open, as do children the
// evidence cannot place; the gear then lists them for review. Names never
// decide a position. Call after PlaceRotations.
func (r *LegacyReport) PlaceLegacyChildren(registry catalog.Registry, definitions map[Target]AssemblyDefinition) error {
	inferred := map[Target]bool{}
	for _, t := range r.Templates {
		inferred[t.Target] = true
	}
	if len(inferred) == 0 {
		return nil
	}
	timeline, err := BuildTimeline(r.Baseline)
	if err != nil {
		return err
	}
	type edge struct {
		parent Target
		part   string
	}
	chosen := map[edge]catalog.WorkshopSlot{}
	for _, s := range timeline.Direct {
		e := edge{directParent(s.ParentID, s.GearID), s.PartID}
		if s.Slot != "" || !inferred[e.parent] {
			continue
		}
		if _, seen := chosen[e]; seen {
			continue
		}
		parent, child := definitions[e.parent], definitions[Target{PartTarget, s.PartID}]
		_, candidates := parent.fittingSlots(registry, child)
		if len(candidates) > 1 {
			side := legacySide(child)
			candidates = slices.DeleteFunc(candidates, func(slot catalog.WorkshopSlot) bool {
				return side == "" || !strings.HasSuffix(slot.Key, "_"+side)
			})
		}
		if len(candidates) == 1 {
			chosen[e] = candidates[0]
		} else {
			chosen[e] = catalog.WorkshopSlot{}
		}
	}
	// A position, or a group of alternatives, holds one part at a time.
	// Leave every placement open that would share one with another part.
	exclusive := func(slot catalog.WorkshopSlot) string {
		switch {
		case slot.Alternative != "":
			return "alternative:" + slot.Alternative
		case !slot.Multiple && slot.Key != "":
			return "slot:" + slot.Key
		}
		return ""
	}
	type held struct {
		span DirectSpan
		edge edge
		new  bool
	}
	groups := map[string][]held{}
	for _, s := range timeline.Direct {
		e := edge{directParent(s.ParentID, s.GearID), s.PartID}
		if !inferred[e.parent] {
			continue
		}
		slot, isNew := chosen[e]
		if s.Slot != "" {
			slot, _ = definitions[e.parent].Template.Slot(s.Slot)
			slot.Key, isNew = s.Slot, false
		}
		if key := exclusive(slot); key != "" {
			k := e.parent.Kind + "/" + e.parent.ID + "/" + key
			groups[k] = append(groups[k], held{s, e, isNew})
		}
	}
	rejected := map[edge]bool{}
	for _, list := range groups {
		for i, a := range list {
			for _, b := range list[i+1:] {
				if a.edge.part == b.edge.part || !a.span.Window().Overlaps(b.span.Window()) {
					continue
				}
				for _, h := range []held{a, b} {
					if h.new {
						rejected[h.edge] = true
					}
				}
			}
		}
	}
	for i := range r.Baseline {
		for j, m := range r.Baseline[i].Moves {
			if m.Slot != "" || m.PartID == "" || m.GearID == "" && m.ParentID == "" {
				continue
			}
			e := edge{directParent(m.ParentID, m.GearID), m.PartID}
			if slot := chosen[e]; slot.Key != "" && !rejected[e] {
				r.Baseline[i].Moves[j].Slot, r.Baseline[i].Moves[j].Exclusive = slot.Key, !slot.Multiple
			}
		}
	}
	r.Positions, r.placed = LegacyPositions{}, map[string]bool{}
	for _, s := range timeline.Direct {
		e := edge{directParent(s.ParentID, s.GearID), s.PartID}
		if s.Slot != "" || !s.End.IsZero() || !inferred[e.parent] {
			continue
		}
		if chosen[e].Key != "" && !rejected[e] {
			r.Positions.Placed++
			r.placed[s.PartID] = true
		} else if OffersPosition(registry, definitions[e.parent], definitions[Target{PartTarget, s.PartID}]) {
			// A part the layout has no position for stays where it is; it
			// is not open for review.
			r.Positions.Open++
		}
	}
	return nil
}

// LegacyPositions counts the parts mounted at takeover in an inferred
// layout: Placed received the only fitting position, Open is left for
// review.
type LegacyPositions struct {
	Placed int `json:"placed"`
	Open   int `json:"open"`
}
