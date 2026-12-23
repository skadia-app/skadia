package workshop

import (
	"maps"
	"reflect"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// An account may delete an own type, template, field or option while items
// still use it. Their recorded identities hold the definitions, so the
// functions below add those back to a copy of the catalog. The current
// catalog always wins over a recorded definition.

// WithRecorded returns the catalog for changing an item to the given details.
// It holds the deleted definitions the item was recorded with, so it stays
// editable. No other item can take them up.
func (p Projection) WithRecorded(c gear.AccountCatalog, t Target, input IdentityInput) gear.AccountCatalog {
	recorded := p.recorded(t)
	var sameType []*Identity
	for _, i := range recorded {
		if i.TypeKey == input.TypeKey {
			sameType = append(sameType, i)
		}
	}
	c = withTypes(c, sameType, true)
	c = p.withTemplate(c, t, recorded, input)
	c = withFields(c, t.Kind, sameType, input)
	c = withOptions(c, recorded, input.Attributes)
	return withPresetType(c, recorded, input)
}

// CodeFieldInUse marks a changed field whose recorded values no longer fit.
const CodeFieldInUse = "fieldInUse"

// FieldUse names an item with a recorded value that a changed field refuses.
type FieldUse struct {
	Field  string
	Target Target
}

// FieldsInUse returns the fields of the new catalog that refuse a value
// recorded under the old one, each with the first item concerned. Such a
// change would lock the item, since its details are checked as a whole.
func (p Projection) FieldsInUse(before, after gear.AccountCatalog) []FieldUse {
	old, changed := map[string]gear.Attribute{}, map[string]bool{}
	for _, a := range before.Attributes {
		old[a.Key] = a
	}
	for _, a := range after.Attributes {
		if b, ok := old[a.Key]; ok && !reflect.DeepEqual(a, b) {
			changed[a.Key] = true
		}
	}
	if len(changed) == 0 {
		return nil
	}
	var out []FieldUse
	for _, t := range slices.SortedFunc(maps.Keys(p.versions), compareTargets) {
		for _, i := range p.recorded(t) {
			for _, key := range slices.Sorted(maps.Keys(i.Attributes)) {
				if !changed[key] || i.Attributes[key] == nil {
					continue
				}
				// Deleted options stay accepted, only the kind of value counts.
				if !withOptions(after, []*Identity{i}, i.Attributes).AcceptsValue(key, i.Attributes[key]) {
					out = append(out, FieldUse{Field: key, Target: t})
					delete(changed, key)
				}
			}
		}
	}
	return out
}

// WithRecordedTypes returns the catalog for reading an inventory. It also
// knows the deleted types of every recorded item.
func (p Projection) WithRecordedTypes(c gear.AccountCatalog) gear.AccountCatalog {
	var all []*Identity
	for _, t := range slices.SortedFunc(maps.Keys(p.versions), compareTargets) {
		all = append(all, p.recorded(t)...)
	}
	return CatalogWithTypes(c, all)
}

// CatalogWithTypes adds the deleted types the identities were recorded with,
// the latest identity first. They are marked as hidden, since they only name
// and classify existing items and no change may choose them.
func CatalogWithTypes(c gear.AccountCatalog, recorded []*Identity) gear.AccountCatalog {
	return withTypes(c, recorded, false)
}

// recorded lists the identities of an item, the latest first.
func (p Projection) recorded(t Target) []*Identity {
	var out []*Identity
	for _, v := range slices.Backward(p.versions[t]) {
		out = append(out, v.identity)
	}
	return out
}

// withTypes adds the missing types of the recorded items. An own type may
// itself be based on another deleted one. An item records the name and the
// defaults of its own type only, so an ancestor that no item was recorded
// with has none; it is left out unless unnamed ancestors are wanted, too.
func withTypes(c gear.AccountCatalog, recorded []*Identity, unnamed bool) gear.AccountCatalog {
	r := c.WorkshopCatalog()
	known := func(t Target) bool {
		types := r.GearTypes
		if t.Kind == PartTarget {
			types = r.ComponentTypes
		}
		_, ok := types[t.ID]
		return ok
	}
	type entry struct {
		of *Identity
		at int
	}
	missing := map[Target]entry{}
	add := func(i *Identity, at int) {
		t := Target{Kind: i.Definition.Target.Kind, ID: i.Definition.TypePath[at]}
		if _, added := missing[t]; !added && !known(t) {
			missing[t] = entry{i, at}
		}
	}
	for _, i := range recorded {
		if path := i.Definition.TypePath; len(path) > 0 && path[0] == i.TypeKey {
			add(i, 0)
		}
	}
	if unnamed {
		for _, i := range recorded {
			for at := range i.Definition.TypePath {
				add(i, at)
			}
		}
	}
	if len(missing) == 0 {
		return c
	}
	return c.With(func(s *gear.GearSchema) {
		for _, t := range slices.SortedFunc(maps.Keys(missing), compareTargets) {
			e := missing[t]
			d := e.of.Definition
			parent := ""
			for _, key := range d.TypePath[e.at+1:] {
				above := Target{Kind: t.Kind, ID: key}
				if _, added := missing[above]; added || known(above) {
					parent = key
					break
				}
			}
			var name Identity
			if e.at == 0 {
				name = *e.of
			}
			if t.Kind == PartTarget {
				s.ComponentTypes = append(s.ComponentTypes, gear.ComponentType{Key: t.ID, ParentKey: parent, Hidden: true,
					LabelDE: name.LabelDE, Labels: name.Labels, Workshop: name.Definition.Defaults})
			} else {
				s.GearTypes = append(s.GearTypes, gear.GearType{Key: t.ID, ParentKey: parent, Hidden: true,
					LabelDE: name.LabelDE, Labels: name.Labels, Scope: d.Scope, DefaultAssignmentRoleKey: d.Role})
			}
		}
	})
}

// withTemplate adds the recorded layout if the account has deleted it or
// assigned it to another type.
func (p Projection) withTemplate(c gear.AccountCatalog, t Target, recorded []*Identity, input IdentityInput) gear.AccountCatalog {
	key := input.TemplateKey
	if key == "" {
		return c
	}
	r := c.WorkshopCatalog()
	d := baseDefinition(r, t, input.TypeKey, "")
	if current, ok := r.Templates[key]; ok && d.accepts(r, current) {
		return c
	}
	var layouts []*catalog.WorkshopTemplate
	for _, i := range recorded {
		layouts = append(layouts, i.Definition.Template)
	}
	for _, layout := range append(layouts, p.Definitions[t].Template) {
		if layout != nil && layout.Key == key && d.accepts(r, *layout) {
			return c.With(func(s *gear.GearSchema) {
				s.Templates = append(slices.DeleteFunc(s.Templates, func(t catalog.WorkshopTemplate) bool { return t.Key == key }), *layout)
			})
		}
	}
	return c
}

// withFields adds the recorded fields that the type no longer offers. A field
// that came with a layout stays only together with that layout.
func withFields(c gear.AccountCatalog, kind string, sameType []*Identity, input IdentityInput) gear.AccountCatalog {
	r := c.WorkshopCatalog()
	types := r.GearTypes
	if kind == PartTarget {
		types = r.ComponentTypes
	}
	offered := catalog.AttributeKeys(types, input.TypeKey)
	for _, key := range slices.Concat(gear.CatalogAttributeKeys(kind == GearTarget), r.Templates[input.TemplateKey].AttributeKeys) {
		offered[key] = true
	}
	var keys []string
	var definitions []gear.Attribute
	for _, key := range slices.Sorted(maps.Keys(input.Attributes)) {
		_, defined := r.Attributes[key]
		if offered[key] && defined {
			continue
		}
		for _, i := range sameType {
			field, ok := i.Fields[key]
			if t := i.Definition.Template; !ok || t != nil && t.Key != input.TemplateKey && slices.Contains(t.AttributeKeys, key) {
				continue
			}
			keys = append(keys, key)
			if !defined {
				definitions = append(definitions, field)
			}
			break
		}
	}
	if len(keys) == 0 {
		return c
	}
	return c.With(func(s *gear.GearSchema) {
		s.Attributes = append(s.Attributes, definitions...)
		if kind == PartTarget {
			for i, t := range s.ComponentTypes {
				if t.Key == input.TypeKey {
					s.ComponentTypes[i].AttributeKeys = slices.Concat(t.AttributeKeys, keys)
				}
			}
			return
		}
		for i, t := range s.GearTypes {
			if t.Key == input.TypeKey {
				s.GearTypes[i].AttributeKeys = slices.Concat(t.AttributeKeys, keys)
			}
		}
	})
}

// withOptions adds the deleted options that the item's values name, if it was
// recorded with them. A deleted set comes back with those options only, since
// a field without its set would take any text.
func withOptions(c gear.AccountCatalog, recorded []*Identity, values map[string]any) gear.AccountCatalog {
	r := c.WorkshopCatalog()
	missing := map[string][]gear.OptionValue{}
	for _, i := range recorded {
		for field, a := range i.Fields {
			if _, used := values[field]; !used {
				continue
			}
			visitOptionSets(a, func(set string) {
				if _, known := r.OptionSets[set]; !known && missing[set] == nil {
					missing[set] = []gear.OptionValue{}
				}
				for _, o := range i.OptionSets[set].Options {
					if !slices.Contains(r.OptionSets[set], o.Key) && names(values[field], o.Key) && names(i.Attributes[field], o.Key) &&
						!slices.ContainsFunc(missing[set], func(m gear.OptionValue) bool { return m.Key == o.Key }) {
						missing[set] = append(missing[set], o)
					}
				}
			})
		}
	}
	if len(missing) == 0 {
		return c
	}
	return c.With(func(s *gear.GearSchema) {
		for i, set := range s.OptionSets {
			if options, ok := missing[set.Key]; ok {
				s.OptionSets[i].Options = slices.Concat(set.Options, options)
				delete(missing, set.Key)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(missing)) {
			s.OptionSets = append(s.OptionSets, gear.OptionSet{Key: key, Options: missing[key]})
		}
	})
}

func visitOptionSets(a gear.Attribute, visit func(string)) {
	if a.OptionSetKey != "" {
		visit(a.OptionSetKey)
	}
	for _, sub := range a.Subfields {
		visitOptionSets(sub, visit)
	}
}

// names reports whether a field value holds the text at any depth.
func names(value any, text string) bool {
	switch v := value.(type) {
	case string:
		return v == text
	case []any:
		return slices.ContainsFunc(v, func(item any) bool { return names(item, text) })
	case map[string]any:
		for _, item := range v {
			if names(item, text) {
				return true
			}
		}
	}
	return false
}

// withPresetType adds the deleted equipment type a part was made for. The
// part records only its key, which the match with equipment needs.
func withPresetType(c gear.AccountCatalog, recorded []*Identity, input IdentityInput) gear.AccountCatalog {
	key := input.PresetGearTypeKey
	if _, known := c.WorkshopCatalog().GearTypes[key]; key == "" || known ||
		!slices.ContainsFunc(recorded, func(i *Identity) bool { return i.PresetGearTypeKey == key }) {
		return c
	}
	return c.With(func(s *gear.GearSchema) {
		s.GearTypes = append(s.GearTypes, gear.GearType{Key: key, Scope: input.Scope, Hidden: true})
	})
}
