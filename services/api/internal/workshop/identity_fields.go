package workshop

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

const serialAttribute = "serial_number"

// NormalizeSerial moves a serial number recorded as an attribute, as for
// equipment and older parts, into SerialNumber, the only place an identity
// keeps it. Two different numbers stay as recorded and return an error.
func (in *IdentityInput) NormalizeSerial() error {
	value, recorded := in.Attributes[serialAttribute]
	if !recorded {
		return nil
	}
	serial, ok := value.(string)
	if !ok {
		return fmt.Errorf("invalid serial number")
	}
	if in.SerialNumber != "" && serial != "" && serial != in.SerialNumber {
		return fmt.Errorf("conflicting serial numbers")
	}
	in.SerialNumber = cmp.Or(in.SerialNumber, serial)
	in.Attributes = maps.Clone(in.Attributes)
	delete(in.Attributes, serialAttribute)
	return nil
}

// RecordAttributes returns the attributes for the stored record of target,
// never nil. Equipment has no column for a serial number and keeps it as an
// attribute.
func (in IdentityInput) RecordAttributes(target Target) map[string]any {
	out := maps.Clone(in.Attributes)
	if out == nil {
		out = map[string]any{}
	}
	if target.Kind == GearTarget && in.SerialNumber != "" {
		out[serialAttribute] = in.SerialNumber
	}
	return out
}

// A template can expose additional inputs such as a drive's speed count.
// Validate the union as a single field set, including cross-field conditions,
// without extending the type on unrelated instances.
func (i *Identity) snapshotFields(c gear.AccountCatalog) error {
	if err := i.NormalizeSerial(); err != nil {
		return err
	}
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
	for k := range i.PreferredUnits {
		units[k] = true
	}
	for _, f := range i.FreeFields {
		units[f.UnitGroup] = true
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

func (i Identity) validateFreeFields(r catalog.Registry) error {
	for k, v := range i.PreferredUnits {
		if !slices.Contains(r.Units[k], v) {
			return fmt.Errorf("unknown unit %q for %q", v, k)
		}
	}
	seen := map[string]bool{}
	for _, f := range i.FreeFields {
		_, reserved := r.Attributes[f.Key]
		if f.Key == "" || strings.TrimSpace(f.Key) != f.Key || reserved || seen[f.Key] || strings.TrimSpace(f.Label) == "" {
			return fmt.Errorf("invalid or duplicate free field %q", f.Key)
		}
		seen[f.Key] = true
		switch f.Value.(type) {
		case string, bool:
			if f.UnitGroup != "" || f.Unit != "" {
				return fmt.Errorf("unexpected unit on %q", f.Key)
			}
		case float64:
			if (f.UnitGroup != "" || f.Unit != "") && !slices.Contains(r.Units[f.UnitGroup], f.Unit) {
				return fmt.Errorf("invalid unit on %q", f.Key)
			}
		default:
			return fmt.Errorf("invalid free field value on %q", f.Key)
		}
	}
	return nil
}
