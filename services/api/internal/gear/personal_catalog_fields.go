package gear

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func (s GearSchema) optionSet(key string) (OptionSet, bool) {
	for _, os := range s.OptionSets {
		if os.Key == key {
			return os, true
		}
	}
	return OptionSet{}, false
}

func (s GearSchema) attribute(key string) (Attribute, bool) {
	for _, a := range s.Attributes {
		if a.Key == key {
			return a, true
		}
	}
	return Attribute{}, false
}

func (s GearSchema) unitGroup(key string) (UnitGroup, bool) {
	for _, group := range s.UnitGroups {
		if group.Key == key {
			return group, true
		}
	}
	return UnitGroup{}, false
}

func (s GearSchema) validatePersonalField(a Attribute, depth int) error {
	if depth > catalog.MaxSubfieldDepth || strings.TrimSpace(a.Key) == "" || !validPersonalLabel(a.LabelDE, a.Labels) {
		return fmt.Errorf("invalid attribute key, label or nesting for %q", a.Key)
	}
	switch a.ValueType {
	case "enum", "enum_with_freetext", "search_enum", "multi_enum":
		if set, ok := s.optionSet(a.OptionSetKey); !ok || len(set.Options) == 0 {
			return fmt.Errorf("unknown or empty option set %q on attribute %q", a.OptionSetKey, a.Key)
		}
	case "unit_number":
		group, ok := s.unitGroup(a.UnitGroup)
		if !ok {
			return fmt.Errorf("unknown unit group %q on attribute %q", a.UnitGroup, a.Key)
		}
		for _, unit := range a.AllowedUnits {
			if !slices.Contains(group.AllowedUnits, unit) {
				return fmt.Errorf("unknown unit %q on attribute %q", unit, a.Key)
			}
		}
	case "string", "boolean", "number", "object", "geometry":
	default:
		return fmt.Errorf("unknown attribute value type %q on %q", a.ValueType, a.Key)
	}
	isObject := a.ValueType == "object" || a.ValueType == "geometry"
	if !isObject && len(a.Subfields) != 0 {
		return fmt.Errorf("non-object attribute %q defines subfields", a.Key)
	}
	if !slices.Contains([]string{"enum", "enum_with_freetext", "search_enum", "multi_enum"}, a.ValueType) && a.OptionSetKey != "" {
		return fmt.Errorf("attribute %q has an unexpected option set", a.Key)
	}
	if a.ValueType != "unit_number" && (a.UnitGroup != "" || len(a.AllowedUnits) > 0) {
		return fmt.Errorf("attribute %q has unexpected units", a.Key)
	}
	seen := map[string]bool{}
	for _, sub := range a.Subfields {
		if seen[sub.Key] {
			return fmt.Errorf("attribute %q repeats subfield %q", a.Key, sub.Key)
		}
		seen[sub.Key] = true
		if err := s.validatePersonalField(sub, depth+1); err != nil {
			return err
		}
	}
	for _, sub := range a.Subfields {
		if sub.ShowWhen != nil && (sub.ShowWhen.Field == sub.Key || !seen[sub.ShowWhen.Field]) {
			return fmt.Errorf("subfield %q has an unknown or recursive visibility field", sub.Key)
		}
	}
	return nil
}

func (s AccountCatalog) validatePersonalVisibility(r catalog.Registry, personal []Attribute) error {
	for _, a := range personal {
		if a.ShowWhen == nil {
			continue
		}
		if a.ShowWhen.Field == a.Key {
			return fmt.Errorf("attribute %q has a recursive visibility field", a.Key)
		}
		other, found := s.attribute(a.ShowWhen.Field)
		if !found {
			return fmt.Errorf("attribute %q references unknown visibility field %q", a.Key, a.ShowWhen.Field)
		}
		if err := s.validateAttributeValue(other, a.ShowWhen.Value); err != nil {
			return fmt.Errorf("attribute %q has an invalid visibility value: %w", a.Key, err)
		}
		for _, types := range []map[string]catalog.Type{r.GearTypes, r.ComponentTypes} {
			for key, t := range types {
				if slices.Contains(t.AttributeKeys, a.Key) && !catalog.AttributeKeys(types, key)[a.ShowWhen.Field] {
					return fmt.Errorf("type %q does not provide visibility field %q for %q", key, a.ShowWhen.Field, a.Key)
				}
			}
		}
	}
	return nil
}

// ComponentAttributes resolves defaults onto an instance without changing
// either the catalog or the supplied values.
func (s AccountCatalog) ComponentAttributes(key string, instance map[string]any) map[string]any {
	return resolveValues(s.WorkshopCatalog().ComponentTypes, key, s.ComponentAttributeDefaults, instance)
}

func (s AccountCatalog) GearAttributes(key string, instance map[string]any) map[string]any {
	return resolveValues(s.WorkshopCatalog().GearTypes, key, s.GearAttributeDefaults, instance)
}

func resolveValues(types map[string]catalog.Type, key string, defaults map[string]map[string]any, instance map[string]any) map[string]any {
	values := make(map[string]any, len(instance))
	for field, value := range instance {
		values[field] = CloneJSONValue(value)
	}
	for range len(types) {
		t, ok := types[key]
		if !ok {
			break
		}
		for field, value := range defaults[key] {
			if _, found := values[field]; !found {
				values[field] = CloneJSONValue(value)
			}
		}
		key = t.ParentKey
	}
	return values
}

// CloneJSONValue deep-copies JSON-shaped attribute values (maps, slices, and
// scalars).
func CloneJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(v))
		for k, item := range v {
			result[k] = CloneJSONValue(item)
		}
		return result
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			result[i] = CloneJSONValue(item)
		}
		return result
	default:
		return value
	}
}

func (s AccountCatalog) ValidateComponentAttributes(key string, values map[string]any) *ValidationError {
	return s.validateTypeAttributeValues(s.WorkshopCatalog().ComponentTypes, key, values, CatalogAttributeKeys(false))
}

func (s AccountCatalog) ValidateGearAttributes(key string, values map[string]any) *ValidationError {
	return s.validateTypeAttributeValues(s.WorkshopCatalog().GearTypes, key, values, CatalogAttributeKeys(true))
}

func (s AccountCatalog) validateTypeAttributeValues(types map[string]catalog.Type, key string, values map[string]any, catalogKeys []string) *ValidationError {
	allowed := catalog.AttributeKeys(types, key)
	for _, k := range catalogKeys {
		allowed[k] = true
	}
	attrs := make([]Attribute, 0, len(allowed))
	if _, found := types[key]; !found {
		// A stored row may keep a type that is not one of this kind, such as
		// a part recorded as equipment and waiting for review. Without
		// values there is nothing to check against it.
		if len(values) == 0 {
			return nil
		}
		return &ValidationError{Field: "typeKey", Code: "gear.schema_validation_failed", Message: fmt.Sprintf("unknown type %q", key), SafeReason: "unknown gear type"}
	}
	for _, field := range slices.Sorted(maps.Keys(values)) {
		if !allowed[field] {
			if _, known := s.attribute(field); known {
				return &ValidationError{
					Field:      field,
					Code:       "gear.schema_validation_failed",
					Message:    fmt.Sprintf("attribute %q is not allowed", field),
					SafeReason: "is not allowed for this gear type",
				}
			}
			return &ValidationError{
				Field:        field,
				Code:         "gear.schema_validation_failed",
				Message:      fmt.Sprintf("attribute %q is not allowed", field),
				SafeReason:   "an unknown attribute is not allowed for this gear type",
				UnknownField: true,
			}
		}
	}
	for _, field := range slices.Sorted(maps.Keys(allowed)) {
		if a, ok := s.attribute(field); ok {
			attrs = append(attrs, s.effectiveUnits(a))
		}
	}
	return s.validateWithShowWhen(attrs, values)
}

func (s AccountCatalog) validateDefaults(types map[string]catalog.Type, key string, values map[string]any) error {
	if len(values) == 0 {
		return nil
	}
	allowed := catalog.AttributeKeys(types, key)
	for _, field := range slices.Sorted(maps.Keys(values)) {
		a, ok := s.attribute(field)
		if !allowed[field] || !ok {
			return fmt.Errorf("type %q has a default for unknown attribute %q", key, field)
		}
		if field == "serial_number" {
			return fmt.Errorf("serial numbers belong to individual instances")
		}
		if err := s.validateAttributeValue(s.effectiveUnits(a), values[field]); err != nil {
			return err
		}
	}
	return nil
}

func (s GearSchema) effectiveUnits(a Attribute) Attribute {
	if len(a.AllowedUnits) == 0 && a.UnitGroup != "" {
		if group, ok := s.unitGroup(a.UnitGroup); ok {
			a.AllowedUnits = group.AllowedUnits
		}
	}
	if len(a.Subfields) > 0 {
		a.Subfields = slices.Clone(a.Subfields)
		for i, sub := range a.Subfields {
			a.Subfields[i] = s.effectiveUnits(sub)
		}
	}
	return a
}
