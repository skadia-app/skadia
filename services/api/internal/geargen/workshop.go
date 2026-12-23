package geargen

import (
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// WorkshopCatalog adapts the schema to the shared catalog validator.
func (s Schema) WorkshopCatalog() catalog.Registry {
	r := catalog.NewRegistry()
	for _, gt := range s.GearTypes {
		r.AddGearType(gt.Key, catalog.Type{ParentKey: gt.ParentKey, Scope: gt.Scope, AttributeKeys: append([]string{}, gt.AttributeKeys...), Role: gt.DefaultAssignmentRoleKey})
	}
	for _, ct := range s.ComponentTypes {
		r.AddComponentType(ct.Key, catalog.Type{ParentKey: ct.ParentKey, AttributeKeys: ct.AttributeKeys})
	}
	for _, a := range s.Attributes {
		r.AddAttribute(a.Key, catalog.Attribute{ValueType: a.ValueType, OptionSetKey: a.OptionSetKey, UnitGroup: a.UnitGroup})
	}
	for _, ug := range s.UnitGroups {
		r.AddUnits(ug.Key, ug.AllowedUnits)
	}
	for _, os := range s.OptionSets {
		keys := make([]string, len(os.Options))
		for i, opt := range os.Options {
			keys[i] = opt.Key
		}
		r.AddOptions(os.Key, keys)
	}
	return r
}
