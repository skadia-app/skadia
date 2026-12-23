package workshop

import (
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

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
