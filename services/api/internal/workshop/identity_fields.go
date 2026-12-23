package workshop

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// A template can expose additional inputs such as a drive's speed count.
// Validate the union as a single field set, including cross-field conditions,
// without extending the type on unrelated instances.
func (i *Identity) snapshotFields(c gear.AccountCatalog) error {
	var keys []string
	if i.Definition.Target.Kind == GearTarget {
		for _, t := range c.GearTypes {
			if t.Key == i.TypeKey {
				i.LabelDE, i.Labels = t.LabelDE, t.Labels
			}
			if slices.Contains(i.Definition.TypePath, t.Key) {
				keys = append(keys, t.AttributeKeys...)
			}
		}
	} else {
		for _, t := range c.ComponentTypes {
			if t.Key == i.TypeKey {
				i.LabelDE, i.Labels = t.LabelDE, t.Labels
			}
			if slices.Contains(i.Definition.TypePath, t.Key) {
				keys = append(keys, t.AttributeKeys...)
			}
		}
	}
	if t := i.Definition.Template; t != nil {
		keys = append(keys, t.AttributeKeys...)
	}
	keys = append(keys, gear.CatalogAttributeKeys(i.Definition.Target.Kind == GearTarget)...)
	schema := gear.AccountCatalog{
		ComponentTypes: []gear.ComponentType{{Key: i.TypeKey, AttributeKeys: keys}},
		Attributes:     c.Attributes, OptionSets: c.OptionSets, UnitGroups: c.UnitGroups}
	if err := schema.ValidateComponentAttributes(i.TypeKey, i.Attributes); err != nil {
		return err
	}

	i.Fields = make(map[string]gear.Attribute)
	units := make(map[string]bool)
	sets := make(map[string]bool)
	var collect func(gear.Attribute)
	collect = func(a gear.Attribute) {
		if a.UnitGroup != "" {
			units[a.UnitGroup] = true
		}
		if a.OptionSetKey != "" {
			sets[a.OptionSetKey] = true
		}
		for _, sub := range a.Subfields {
			collect(sub)
		}
	}
	for _, a := range c.Attributes {
		if _, ok := i.Attributes[a.Key]; ok {
			i.Fields[a.Key] = a
			collect(a)
		}
	}
	if i.Definition.Target.Kind == PartTarget {
		if d, ok := c.WorkshopCatalog().Part(i.TypeKey); ok {
			for _, m := range d.Measurements {
				units[m.UnitGroup] = true
			}
		}
	}
	i.OptionSets = map[string]gear.OptionSet{}
	for _, set := range c.OptionSets {
		if sets[set.Key] {
			i.OptionSets[set.Key] = set
		}
	}
	i.UnitGroups = map[string]gear.UnitGroup{}
	for _, group := range c.UnitGroups {
		if units[group.Key] {
			i.UnitGroups[group.Key] = group
		}
	}
	return nil
}
