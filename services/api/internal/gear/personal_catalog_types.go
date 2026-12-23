package gear

import (
	"fmt"
	"maps"
	"slices"
)

func (s *AccountCatalog) mergeTypes(p PersonalCatalog) error {
	s.GearTypes = slices.Clone(s.GearTypes)
	s.ComponentTypes = slices.Clone(s.ComponentTypes)
	gearIndex := make(map[string]int, len(s.GearTypes))
	componentIndex := make(map[string]int, len(s.ComponentTypes))
	for i, gt := range s.GearTypes {
		gearIndex[gt.Key] = i
	}
	for i, ct := range s.ComponentTypes {
		componentIndex[ct.Key] = i
	}
	for _, gt := range p.GearTypes {
		_, exists := gearIndex[gt.Key]
		if err := checkPersonalKey("gear type", gt.Key, exists); err != nil {
			return err
		}
		if !validPersonalLabel(gt.LabelDE, gt.Labels) {
			return fmt.Errorf("gear type %q requires a label", gt.Key)
		}
		gearIndex[gt.Key] = len(s.GearTypes)
		s.GearTypes = append(s.GearTypes, gt)
	}
	personalWorkshops := map[string]PartDefaults{}
	for _, ct := range p.ComponentTypes {
		_, exists := componentIndex[ct.Key]
		if err := checkPersonalKey("component type", ct.Key, exists); err != nil {
			return err
		}
		if !validPersonalLabel(ct.LabelDE, ct.Labels) || len(ct.SubtypeKeys) != 0 {
			return fmt.Errorf("component type %q requires a label and derives subtypes from parent keys", ct.Key)
		}
		if ct.Group != "" || ct.Usage != "" {
			return fmt.Errorf("component type %q derives its group and usage from its parent", ct.Key)
		}
		if ct.Workshop != nil {
			personalWorkshops[ct.Key] = *ct.Workshop
			ct.Workshop = nil
		}
		componentIndex[ct.Key] = len(s.ComponentTypes)
		s.ComponentTypes = append(s.ComponentTypes, ct)
	}
	for _, key := range slices.Sorted(maps.Keys(p.GearOverrides)) {
		o := p.GearOverrides[key]
		i, ok := gearIndex[key]
		if !ok {
			return fmt.Errorf("unknown gear type %q", key)
		}
		gt := &s.GearTypes[i]
		var err error
		gt.AttributeKeys, err = s.addTypeAttributes(key, gt.AttributeKeys, o.AttributeKeys)
		if err != nil {
			return err
		}
		gt.HiddenAttributeKeys = offerAgain(gt.HiddenAttributeKeys, o.AttributeKeys)
		gt.Slots = slices.Concat(gt.Slots, o.Slots)
		s.GearAttributeDefaults[key] = o.AttributeDefaults
	}
	for _, key := range slices.Sorted(maps.Keys(p.ComponentOverrides)) {
		o := p.ComponentOverrides[key]
		i, ok := componentIndex[key]
		if !ok {
			return fmt.Errorf("unknown component type %q", key)
		}
		ct := &s.ComponentTypes[i]
		var err error
		ct.AttributeKeys, err = s.addTypeAttributes(key, ct.AttributeKeys, o.AttributeKeys)
		if err != nil {
			return err
		}
		ct.HiddenAttributeKeys = offerAgain(ct.HiddenAttributeKeys, o.AttributeKeys)
		s.ComponentAttributeDefaults[key] = o.AttributeDefaults
		if o.Workshop != nil {
			if i < len(s.ComponentTypes)-len(p.ComponentTypes) &&
				(o.Workshop.Behavior != "" || o.Workshop.QuantityAttribute != "" || o.Workshop.SourceGearType != "" ||
					o.Workshop.SpeedAttribute != "" || o.Workshop.RotationMeasurement != "" || o.Workshop.Scopes != nil || o.Workshop.MountsOn != nil) {
				return fmt.Errorf("component %q has protected system behavior", key)
			}
			personalWorkshops[key] = o.Workshop.Inherit(personalWorkshops[key])
		}
	}
	if err := s.resolveGearTypes(gearIndex, componentIndex, len(p.GearTypes), p.GearOverrides); err != nil {
		return err
	}
	firstPersonal := len(s.ComponentTypes) - len(p.ComponentTypes)
	for i := firstPersonal; i < len(s.ComponentTypes); i++ {
		ct := s.ComponentTypes[i]
		if err := s.validateTypeAttributes(ct.Key, ct.AttributeKeys); err != nil {
			return err
		}
		if ct.ParentKey != "" {
			parent, ok := componentIndex[ct.ParentKey]
			if !ok {
				return fmt.Errorf("unknown parent %q of %q", ct.ParentKey, ct.Key)
			}
			s.ComponentTypes[parent].SubtypeKeys = slices.Concat(s.ComponentTypes[parent].SubtypeKeys, []string{ct.Key})
		}
	}
	if len(personalWorkshops) > 0 {
		registry := s.WorkshopCatalog()
		for i, ct := range s.ComponentTypes {
			if part, ok := registry.PartWithPersonalDefaults(ct.Key, personalWorkshops); ok {
				s.ComponentTypes[i].Workshop = &part
			}
		}
	}
	return nil
}

func (s *AccountCatalog) resolveGearTypes(gearIndex, componentIndex map[string]int, personalCount int, overrides map[string]GearOverride) error {
	systemCount := len(s.GearTypes) - personalCount
	roles := make(map[string]bool, len(s.AssignmentRoles))
	for _, role := range s.AssignmentRoles {
		roles[role.Key] = true
	}
	for i := range s.GearTypes {
		gt := &s.GearTypes[i]
		if i >= systemCount {
			if err := s.validateTypeAttributes(gt.Key, gt.AttributeKeys); err != nil {
				return err
			}
			parent := gt.ParentKey
			for range len(s.GearTypes) {
				if parent == "" {
					break
				}
				index, ok := gearIndex[parent]
				if !ok {
					return fmt.Errorf("unknown parent %q of %q", parent, gt.Key)
				}
				p := s.GearTypes[index]
				if gt.Scope == "" {
					gt.Scope = p.Scope
				}
				if gt.DefaultAssignmentRoleKey == "" {
					gt.DefaultAssignmentRoleKey = p.DefaultAssignmentRoleKey
				}
				parent = p.ParentKey
			}
			if parent != "" {
				return fmt.Errorf("cyclic gear ancestry of %q", gt.Key)
			}
			if !IsValidScope(gt.Scope) || !roles[gt.DefaultAssignmentRoleKey] {
				return fmt.Errorf("gear type %q requires a valid scope and assignment role", gt.Key)
			}
			for _, m := range gt.ModifierKeys {
				if !IsApplicableModifier(m) {
					return fmt.Errorf("gear type %q references unknown modifier %q", gt.Key, m)
				}
			}
		}
		if i < systemCount && len(overrides[gt.Key].Slots) == 0 {
			continue
		}
		inherited := map[string]bool{}
		for parent, n := gt.ParentKey, 0; parent != "" && n < len(s.GearTypes); n++ {
			pi, ok := gearIndex[parent]
			if !ok {
				break
			}
			for _, slot := range s.GearTypes[pi].Slots {
				inherited[slot.Key] = true
			}
			parent = s.GearTypes[pi].ParentKey
		}
		seen := map[string]bool{}
		privateSlots := len(gt.Slots) - len(overrides[gt.Key].Slots)
		if i >= systemCount {
			privateSlots = 0
		}
		for j, slot := range gt.Slots {
			_, knownComponent := componentIndex[slot.ComponentType]
			if j >= privateSlots {
				if err := checkPersonalKey("gear slot", slot.Key, seen[slot.Key] || inherited[slot.Key]); err != nil {
					return fmt.Errorf("gear type %q: %w", gt.Key, err)
				}
				if !knownComponent || !validPersonalLabel(slot.LabelDE, slot.Labels) {
					return fmt.Errorf("gear type %q slot %q requires a component type and labels", gt.Key, slot.Key)
				}
			}
			seen[slot.Key] = true
		}
	}
	return nil
}

func (s *AccountCatalog) addTypeAttributes(key string, current, extra []string) ([]string, error) {
	if err := s.validateTypeAttributes(key, extra); err != nil {
		return nil, err
	}
	all := slices.Clone(current)
	for _, field := range extra {
		if !slices.Contains(all, field) {
			all = append(all, field)
		}
	}
	return all, nil
}

// offerAgain drops the fields from hidden that an account added on its own.
func offerAgain(hidden, own []string) []string {
	return slices.DeleteFunc(slices.Clone(hidden), func(key string) bool { return slices.Contains(own, key) })
}

func (s AccountCatalog) validateTypeAttributes(typeKey string, fields []string) error {
	seen := map[string]bool{}
	for _, k := range fields {
		if _, ok := s.attribute(k); !ok {
			return fmt.Errorf("type %q references unknown attribute %q", typeKey, k)
		}
		if seen[k] {
			return fmt.Errorf("type %q repeats attribute %q", typeKey, k)
		}
		seen[k] = true
	}
	return nil
}
