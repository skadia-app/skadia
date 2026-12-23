package catalog

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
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
	switch p.RemovalDefault {
	case "", RemovalStore:
	case RemovalRetire:
		// A fill is consumed whenever it leaves its assembly.
		if p.Behavior == BehaviorFill {
			return fmt.Errorf("a fill has no removal default")
		}
	default:
		return fmt.Errorf("unknown removal default %q", p.RemovalDefault)
	}
	if p.SpeedAttribute != "" && (!attributes[p.SpeedAttribute] || r.Attributes[p.SpeedAttribute].ValueType != "number") {
		return fmt.Errorf("invalid speed attribute %q", p.SpeedAttribute)
	}
	seen := map[string]bool{}
	for _, m := range p.Measurements {
		if m.Key == "" || seen[m.Key] || !validLabels(m.Labels) {
			return fmt.Errorf("invalid or duplicate measurement %q", m.Key)
		}
		seen[m.Key] = true
		if !slices.Contains(r.Units[m.UnitGroup], m.Unit) {
			return fmt.Errorf("unknown measurement unit %q in %q", m.Unit, m.UnitGroup)
		}
		if m.Direction != "increasing" && m.Direction != "decreasing" {
			return fmt.Errorf("invalid measurement direction %q", m.Direction)
		}
		if m.Limit != nil && !finite(*m.Limit) {
			return fmt.Errorf("invalid measurement limit")
		}
		if m.Key == p.RotationMeasurement && (m.Unit != "%" || m.Direction != "increasing") {
			return fmt.Errorf("rotation requires increasing percent wear")
		}
	}
	if p.RotationMeasurement != "" && (p.Behavior != BehaviorReusable || !seen[p.RotationMeasurement] || p.SpeedAttribute == "") {
		return fmt.Errorf("invalid rotation measurement or speed")
	}
	for _, synonym := range p.Synonyms {
		if !validLabels(synonym) {
			return fmt.Errorf("invalid synonym")
		}
	}
	return validateDefaults(p.Metrics, p.Tasks)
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

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func validateDefaults(metrics []string, tasks []TaskDefault) error {
	if !Unique(metrics) {
		return fmt.Errorf("invalid or duplicate metrics")
	}
	for _, metric := range metrics {
		// Elapsed days are no reading to show, but recorded catalogs may list them.
		if !gearmetrics.Metric(metric).Is(gearmetrics.Counter | gearmetrics.Derived | gearmetrics.Interval) {
			return fmt.Errorf("unknown metric %q", metric)
		}
	}
	seen := map[string]bool{}
	for _, t := range tasks {
		if seen[t.Key] || t.Key == "" || !validLabels(t.Labels) || len(t.Conditions) == 0 {
			return fmt.Errorf("invalid or duplicate task %q", t.Key)
		}
		seen[t.Key] = true
		if !ValidWarningPercent(t.WarningPercent) {
			return fmt.Errorf("invalid warning percent on %q", t.Key)
		}
		limits := map[string]bool{}
		for _, c := range t.Conditions {
			lead := 0
			if c.Lead != nil {
				if lead = *c.Lead; lead == 0 {
					return fmt.Errorf("empty lead on %q", t.Key)
				}
			}
			if err := ValidateCondition(c.Metric, c.Limit, lead); err != nil || limits[c.Metric] {
				return fmt.Errorf("invalid or duplicate condition %q on %q: %w", c.Metric, t.Key, err)
			}
			limits[c.Metric] = true
		}
	}
	return nil
}
