package catalog

import (
	"fmt"
	"strings"
)

// Registry indexes only the schema fields needed for workshop resolution.
// Treat the source definitions and the returned values as immutable.
type Registry struct {
	GearTypes      map[string]Type
	ComponentTypes map[string]Type
	Attributes     map[string]Attribute
	OptionSets     map[string][]string
	Units          map[string][]string
	Templates      map[string]WorkshopTemplate
	duplicate      string
}

type Type struct {
	ParentKey, Scope, Role string
	AttributeKeys          []string
	Workshop               *PartDefaults
	// Ages marks equipment types that age with time; parts carry the flag
	// in their workshop defaults.
	Ages bool
}

type Attribute struct {
	ValueType, OptionSetKey, UnitGroup string
}

func NewRegistry(templates []WorkshopTemplate) Registry {
	r := Registry{
		GearTypes:      map[string]Type{},
		ComponentTypes: map[string]Type{},
		Attributes:     map[string]Attribute{},
		OptionSets:     map[string][]string{},
		Units:          map[string][]string{},
		Templates:      map[string]WorkshopTemplate{},
	}
	for _, t := range templates {
		add(&r, r.Templates, t.Key, t)
	}
	return r
}

func add[V any](r *Registry, items map[string]V, key string, v V) {
	if _, exists := items[key]; exists || key == "" {
		r.duplicate = fmt.Sprintf("duplicate or empty key %q", key)
	}
	items[key] = v
}

// PersonalPrefix starts the key of every entry the account added itself.
const PersonalPrefix = "personal."

// IsPersonal reports whether a key belongs to an entry the account added
// itself rather than to the shared catalog.
func IsPersonal(key string) bool { return strings.HasPrefix(key, PersonalPrefix) }

func (r *Registry) AddGearType(key string, t Type)          { add(r, r.GearTypes, key, t) }
func (r *Registry) AddComponentType(key string, t Type)     { add(r, r.ComponentTypes, key, t) }
func (r *Registry) AddAttribute(key string, a Attribute)    { add(r, r.Attributes, key, a) }
func (r *Registry) AddUnits(key string, units []string)     { add(r, r.Units, key, units) }
func (r *Registry) AddOptions(key string, options []string) { add(r, r.OptionSets, key, options) }

// Part returns the effective system defaults, following actual parent keys.
// An unrecognized type or a cycle cannot acquire a valid fallback.
func (r Registry) Part(key string) (PartDefaults, bool) {
	return r.PartWithPersonalDefaults(key, nil)
}

// PartWithPersonalDefaults searches the personal layer first, using the
// most specific type in each layer independently.
func (r Registry) PartWithPersonalDefaults(key string, overrides map[string]PartDefaults) (PartDefaults, bool) {
	var system, personal PartDefaults
	for range len(r.ComponentTypes) {
		t, ok := r.ComponentTypes[key]
		if !ok {
			return PartDefaults{}, false
		}
		if t.Workshop != nil {
			system = system.Inherit(*t.Workshop)
		}
		if own, ok := overrides[key]; ok {
			personal = personal.Inherit(own)
		}
		if t.ParentKey == "" {
			p := personal.Inherit(system)
			if p.Behavior == "" {
				p.Behavior = BehaviorReusable
			}
			return p, true
		}
		key = t.ParentKey
	}
	return PartDefaults{}, false
}

// GearAges reports whether an equipment type or one of its ancestors ages
// with time.
func (r Registry) GearAges(key string) bool {
	for range len(r.GearTypes) {
		t, ok := r.GearTypes[key]
		if !ok {
			return false
		}
		if t.Ages {
			return true
		}
		key = t.ParentKey
	}
	return false
}

// Accepts tests type ancestry only. Slot occupancy, conditions and the
// individual part's technical attributes are evaluated separately.
func (r Registry) Accepts(slot WorkshopSlot, partType string) bool {
	return IsA(r.ComponentTypes, partType, slot.ComponentType)
}

// IsA reports whether a type is the other one or a specialization of it.
func IsA(types map[string]Type, key, ancestor string) bool {
	matched := false
	for range len(types) {
		t, ok := types[key]
		if !ok {
			return false
		}
		matched = matched || key == ancestor
		if t.ParentKey == "" {
			return matched
		}
		key = t.ParentKey
	}
	return false
}

// Lineage lists a known type and its ancestors, the most specific first. It is
// empty for an unknown type.
func Lineage(types map[string]Type, key string) []string {
	var path []string
	for range len(types) {
		t, ok := types[key]
		if !ok {
			break
		}
		path = append(path, key)
		if key = t.ParentKey; key == "" {
			break
		}
	}
	return path
}

// AttributeKeys returns the fields a type and its ancestors list.
func AttributeKeys(types map[string]Type, key string) map[string]bool {
	keys := map[string]bool{}
	for range len(types) {
		t, ok := types[key]
		if !ok {
			break
		}
		for _, field := range t.AttributeKeys {
			keys[field] = true
		}
		key = t.ParentKey
	}
	return keys
}
