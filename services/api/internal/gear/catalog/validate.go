package catalog

import (
	"fmt"
	"strings"
)

func (r Registry) Validate() error {
	if r.duplicate != "" {
		return fmt.Errorf("workshop catalog: %s", r.duplicate)
	}
	for key := range r.GearTypes {
		if err := validateParents(r.GearTypes, key); err != nil {
			return err
		}
	}
	for key := range r.ComponentTypes {
		if err := validateParents(r.ComponentTypes, key); err != nil {
			return err
		}
		p, _ := r.Part(key)
		if err := r.validatePart(key, p); err != nil {
			return fmt.Errorf("component %q: %w", key, err)
		}
	}
	return nil
}

func validateParents(types map[string]Type, key string) error {
	for range len(types) {
		t, ok := types[key]
		if !ok {
			return fmt.Errorf("unknown parent %q", key)
		}
		if t.ParentKey == "" {
			return nil
		}
		key = t.ParentKey
	}
	return fmt.Errorf("unknown or cyclic parent %q", key)
}

func (r Registry) knowsScope(scope string) bool {
	for _, t := range r.GearTypes {
		if t.Scope == scope {
			return true
		}
	}
	return false
}

func (r Registry) validatePart(key string, p PartDefaults) error {
	attributes := AttributeKeys(r.ComponentTypes, key)
	for _, scope := range p.Scopes {
		if !r.knowsScope(scope) {
			return fmt.Errorf("unknown scope %q", scope)
		}
	}
	if !Unique(p.Scopes) {
		return fmt.Errorf("duplicate scopes")
	}
	for _, parent := range p.MountsOn {
		if _, known := r.ComponentTypes[parent]; !known || parent == key {
			return fmt.Errorf("cannot mount on %q", parent)
		}
	}
	if p.Behavior != BehaviorFill && p.SourceGearType != "" {
		return fmt.Errorf("only a fill can use a source purchase")
	}
	quantity := r.Attributes[p.QuantityAttribute]
	switch p.Behavior {
	case BehaviorReusable:
		if p.QuantityAttribute != "" {
			return fmt.Errorf("unexpected quantity attribute")
		}
	case BehaviorSet:
		if !attributes[p.QuantityAttribute] || quantity.ValueType != "number" {
			return fmt.Errorf("set needs a numeric quantity attribute")
		}
	case BehaviorFill:
		if !attributes[p.QuantityAttribute] || quantity.ValueType != "unit_number" || quantity.UnitGroup != "volume" {
			return fmt.Errorf("fill needs a volume attribute")
		}
		if p.SourceGearType != "" && r.GearTypes[p.SourceGearType].Role != "consumable" {
			return fmt.Errorf("unknown consumable %q", p.SourceGearType)
		}
	default:
		return fmt.Errorf("unknown behavior %q", p.Behavior)
	}
	for _, synonym := range p.Synonyms {
		if !validLabels(synonym) {
			return fmt.Errorf("invalid synonym")
		}
	}
	return nil
}

func validLabels(labels Labels) bool {
	if len(labels) == 0 {
		return false
	}
	for _, v := range labels {
		if strings.TrimSpace(v) == "" {
			return false
		}
	}
	return true
}

// Unique reports whether a list names every key once and none is empty.
func Unique(keys []string) bool {
	seen := map[string]bool{}
	for _, k := range keys {
		if k == "" || seen[k] {
			return false
		}
		seen[k] = true
	}
	return true
}
