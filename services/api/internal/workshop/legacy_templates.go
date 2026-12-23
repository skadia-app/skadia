package workshop

import (
	"maps"
	"slices"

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
