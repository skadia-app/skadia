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
	checked := map[string]bool{}
	for key, t := range r.Templates {
		if err := r.validateTemplate(t); err != nil {
			return fmt.Errorf("template %q: %w", key, err)
		}
		if err := r.checkNesting(key, checked); err != nil {
			return err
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

func (r Registry) checkNesting(key string, checked map[string]bool) error {
	if done, seen := checked[key]; seen {
		if !done {
			return fmt.Errorf("cyclic template %q", key)
		}
		return nil
	}
	checked[key] = false
	for _, slot := range r.Templates[key].Slots {
		if slot.Template != "" {
			if err := r.checkNesting(slot.Template, checked); err != nil {
				return err
			}
		}
	}
	checked[key] = true
	return nil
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

func (r Registry) validateTemplate(t WorkshopTemplate) error {
	if (t.GearType == "") == (t.ComponentType == "") || !validLabels(t.Labels) {
		return fmt.Errorf("expected labels and exactly one target")
	}
	if t.GearType != "" {
		if gt, ok := r.GearTypes[t.GearType]; !ok || gt.Role == "consumable" || gt.Role == "sensor" {
			return fmt.Errorf("invalid gear type %q", t.GearType)
		}
	} else if p, ok := r.Part(t.ComponentType); !ok || p.Behavior == BehaviorFill {
		return fmt.Errorf("invalid assembly type %q", t.ComponentType)
	}
	if err := validateDefaults(t.Metrics, t.Tasks); err != nil {
		return err
	}
	if !Unique(t.AttributeKeys) {
		return fmt.Errorf("invalid or duplicate template attribute")
	}
	for _, k := range t.AttributeKeys {
		if _, ok := r.Attributes[k]; !ok {
			return fmt.Errorf("unknown attribute %q", k)
		}
	}
	for k, labels := range t.Groups {
		if k == "" || !validLabels(labels) {
			return fmt.Errorf("invalid group %q", k)
		}
	}
	seen := map[string]bool{}
	alternatives := map[string]int{}
	projected := map[string]bool{}
	for _, s := range t.Slots {
		if seen[s.Key] || s.Key == "" {
			return fmt.Errorf("invalid or duplicate slot %q", s.Key)
		}
		seen[s.Key] = true
		if s.Alternative != "" {
			alternatives[s.Alternative]++
		}
		if err := r.validateSlot(t, s); err != nil {
			return fmt.Errorf("slot %q: %w", s.Key, err)
		}
		for _, pos := range s.Projects {
			if projected[pos] {
				return fmt.Errorf("duplicate projected position %q", pos)
			}
			projected[pos] = true
		}
	}
	for k, n := range alternatives {
		if n < 2 {
			return fmt.Errorf("missing alternative to %q", k)
		}
	}
	return nil
}

func (r Registry) validateSlot(t WorkshopTemplate, s WorkshopSlot) error {
	part, ok := r.Part(s.ComponentType)
	if !ok {
		return fmt.Errorf("unknown component type %q", s.ComponentType)
	}
	if len(s.Measurements) > 0 || len(s.Tasks) > 0 {
		if err := r.validatePart(s.ComponentType, s.Defaults(part)); err != nil {
			return err
		}
	}
	if s.Group != "" && t.Groups[s.Group] == nil {
		return fmt.Errorf("unknown group %q", s.Group)
	}
	if s.Labels != nil && !validLabels(s.Labels) {
		return fmt.Errorf("invalid slot labels")
	}
	if s.SpeedAttribute != "" && (part.SpeedAttribute == "" || !slices.Contains(t.AttributeKeys, s.SpeedAttribute) || r.Attributes[s.SpeedAttribute].ValueType != "number") {
		return fmt.Errorf("invalid slot speed attribute")
	}
	seen := map[string]bool{}
	for _, c := range s.When {
		if !slices.Contains(t.AttributeKeys, c.Ref) || seen[c.Ref] || len(c.Values) == 0 || !Unique(slices.Concat(c.Values, c.OptionalValues)) {
			return fmt.Errorf("unknown or repeated condition %q", c.Ref)
		}
		seen[c.Ref] = true
		options := r.OptionSets[r.Attributes[c.Ref].OptionSetKey]
		for _, v := range slices.Concat(c.Values, c.OptionalValues) {
			if !slices.Contains(options, v) {
				return fmt.Errorf("invalid condition value %q for %q", v, c.Ref)
			}
		}
	}
	if part.Behavior == BehaviorFill {
		if t.ComponentType == "" || s.Multiple || len(s.RequiresClosed) == 0 || !Unique(s.RequiresClosed) {
			return fmt.Errorf("fill requires an exclusive closed assembly")
		}
		for _, k := range s.RequiresClosed {
			sibling, ok := t.Slot(k)
			p, _ := r.Part(sibling.ComponentType)
			if !ok || k == s.Key || p.Behavior == BehaviorFill || (s.Alternative != "" && sibling.Alternative == s.Alternative) {
				return fmt.Errorf("invalid closure slot %q", k)
			}
		}
	} else if len(s.RequiresClosed) > 0 {
		return fmt.Errorf("only fills require closure")
	}
	if s.Template == "" {
		if len(s.Projects)+len(s.Omits) > 0 {
			return fmt.Errorf("projection or omission requires a nested template")
		}
		return nil
	}
	child, ok := r.Templates[s.Template]
	if !ok || child.ComponentType != s.ComponentType {
		return fmt.Errorf("missing or incompatible nested template %q", s.Template)
	}
	for _, k := range s.Omits {
		if _, ok := child.Slot(k); !ok {
			return fmt.Errorf("invalid omission %q", k)
		}
	}
	for k, pos := range s.Projects {
		local, ok := child.Slot(k)
		if !ok || pos == "" {
			return fmt.Errorf("invalid projection %q to %q", k, pos)
		}
		if direct, ok := t.Slot(pos); ok && (direct.ComponentType != local.ComponentType || direct.Multiple != local.Multiple) {
			return fmt.Errorf("incompatible projected slot %q", pos)
		}
	}
	return nil
}
