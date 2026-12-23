// Package catalog defines workshop defaults and validates the references
// shared by the schema generator and effective account catalogs.
package catalog

import (
	"cmp"
	"maps"
	"slices"
)

type Labels map[string]string

// PartDefaults are suggestions for a new instance. RotationMeasurement
// opts a type into rotation and names the wear series used by that rotation.
// RemovalDefault preselects what happens to a removed part that is not
// swapped elsewhere: RemovalRetire for wear parts that are rarely refitted,
// empty to keep it in stock. It is a suggestion only; storing stays possible.
// Ages marks parts that age with time regardless of use, such as tyres and
// fills; the workshop shows their age.
type PartDefaults struct {
	Behavior string   `yaml:"behavior" json:"behavior,omitempty"`
	Icon     string   `yaml:"icon" json:"icon,omitempty"`
	Scopes   []string `yaml:"scopes" json:"scopes,omitempty"`
	// MountsOn names part types it also sits on directly, without a layout
	// that offers a position there, e.g. a chainring on crank arms.
	MountsOn            []string             `yaml:"mounts_on" json:"mountsOn,omitempty"`
	Synonyms            []Labels             `yaml:"synonyms" json:"synonyms,omitempty"`
	Metrics             []string             `yaml:"metrics" json:"metrics,omitempty"`
	QuantityAttribute   string               `yaml:"quantity_attribute" json:"quantityAttribute,omitempty"`
	SourceGearType      string               `yaml:"source_gear_type" json:"sourceGearType,omitempty"`
	SpeedAttribute      string               `yaml:"speed_attribute" json:"speedAttribute,omitempty"`
	RotationMeasurement string               `yaml:"rotation_measurement" json:"rotationMeasurement,omitempty"`
	RemovalDefault      string               `yaml:"removal_default" json:"removalDefault,omitempty"`
	Ages                bool                 `yaml:"ages" json:"ages,omitempty"`
	Measurements        []MeasurementDefault `yaml:"measurements" json:"measurements,omitempty"`
	Tasks               []TaskDefault        `yaml:"tasks" json:"tasks,omitempty"`
}

// Values of PartDefaults.Behavior.
const (
	BehaviorReusable = "reusable"
	BehaviorSet      = "set"
	BehaviorFill     = "fill"
)

// MaxSubfieldDepth limits the nesting of attribute subfields. A root
// attribute has depth 0, its immediate subfields have depth 1.
const MaxSubfieldDepth = 5

// Removal defaults of PartDefaults.RemovalDefault.
const (
	RemovalStore  = "store"
	RemovalRetire = "retire"
)

type MeasurementDefault struct {
	Key       string   `yaml:"key" json:"key"`
	Labels    Labels   `yaml:"labels" json:"labels"`
	UnitGroup string   `yaml:"unit_group" json:"unitGroup"`
	Unit      string   `yaml:"unit" json:"unit"`
	Direction string   `yaml:"direction" json:"direction"`
	Limit     *float64 `yaml:"limit" json:"limit,omitempty"`
}

type TaskDefault struct {
	Key            string          `yaml:"key" json:"key"`
	Labels         Labels          `yaml:"labels" json:"labels"`
	Conditions     []TaskCondition `yaml:"conditions" json:"conditions"`
	WarningPercent *float64        `yaml:"warning_percent" json:"warningPercent,omitempty"`
}

type TaskCondition struct {
	Metric string  `yaml:"metric" json:"metric"`
	Limit  float64 `yaml:"limit" json:"limit"`
	Lead   *int    `yaml:"lead" json:"lead,omitempty"`
}

// WorkshopTemplate describes optional positions for one gear or assembly
// type. AttributeKeys are the inputs used when applying this template. A
// hidden template is not offered; it still names positions of parts that use it.
type WorkshopTemplate struct {
	Key           string            `yaml:"key" json:"key"`
	Labels        Labels            `yaml:"labels" json:"labels"`
	GearType      string            `yaml:"gear_type" json:"gearType,omitempty"`
	ComponentType string            `yaml:"component_type" json:"componentType,omitempty"`
	AttributeKeys []string          `yaml:"attribute_keys" json:"attributeKeys,omitempty"`
	Metrics       []string          `yaml:"metrics" json:"metrics,omitempty"`
	Tasks         []TaskDefault     `yaml:"tasks" json:"tasks,omitempty"`
	Groups        map[string]Labels `yaml:"groups" json:"groups,omitempty"`
	Hidden        bool              `yaml:"hidden" json:"hidden,omitempty"`
	Slots         []WorkshopSlot    `yaml:"slots" json:"slots"`
}

// WorkshopSlot is exclusive unless Multiple is set. Alternative identifies
// mutually exclusive choices at this parent. Projects maps local child keys
// in Template to effective positions, including direct positions on the gear.
// Omits lists local child keys of Template that this position does not offer.
// RequiresClosed lists sibling slots involved in confirming a closed assembly.
type WorkshopSlot struct {
	Key               string               `yaml:"key" json:"key"`
	Labels            Labels               `yaml:"labels" json:"labels,omitempty"`
	ComponentType     string               `yaml:"component_type" json:"componentType"`
	Group             string               `yaml:"group" json:"group,omitempty"`
	Multiple          bool                 `yaml:"multiple" json:"multiple,omitempty"`
	Alternative       string               `yaml:"alternative" json:"alternative,omitempty"`
	When              []SlotCondition      `yaml:"when" json:"when,omitempty"`
	SpeedAttribute    string               `yaml:"speed_attribute" json:"speedAttribute,omitempty"`
	Template          string               `yaml:"template" json:"template,omitempty"`
	Projects          map[string]string    `yaml:"projects" json:"projects,omitempty"`
	Omits             []string             `yaml:"omits" json:"omits,omitempty"`
	RequiresClosed    []string             `yaml:"requires_closed" json:"requiresClosed,omitempty"`
	AttributeDefaults map[string]any       `yaml:"-" json:"attributeDefaults,omitempty"`
	Measurements      []MeasurementDefault `yaml:"-" json:"measurements,omitempty"`
	Tasks             []TaskDefault        `yaml:"-" json:"tasks,omitempty"`
}

type SlotCondition struct {
	Ref            string   `yaml:"ref" json:"ref"`
	Values         []string `yaml:"values" json:"values"`
	OptionalValues []string `yaml:"optional_values" json:"optionalValues,omitempty"`
}

// Availability combines conditions with AND. Missing inputs leave the
// choice open unless another condition already rules out the position.
func (s WorkshopSlot) Availability(values map[string]string) string {
	result := "offered"
	for _, c := range s.When {
		if v := values[c.Ref]; v == "" || slices.Contains(c.OptionalValues, v) {
			result = "optional"
		} else if !slices.Contains(c.Values, v) {
			return "excluded"
		}
	}
	return result
}

// Defaults applies the slot's selected maintenance and measurement suggestions.
func (s WorkshopSlot) Defaults(p PartDefaults) PartDefaults {
	return PartDefaults{Measurements: s.Measurements, Tasks: s.Tasks}.Inherit(p)
}

// VisitTasks visits the suggested tasks of the template and its positions.
func (t WorkshopTemplate) VisitTasks(visit func([]TaskDefault)) {
	visit(t.Tasks)
	for _, slot := range t.Slots {
		visit(slot.Tasks)
	}
}

func (t WorkshopTemplate) Slot(key string) (WorkshopSlot, bool) {
	for _, slot := range t.Slots {
		if slot.Key == key {
			return slot, true
		}
	}
	return WorkshopSlot{}, false
}

// Positions supplies the projection for a child attached to a movable
// assembly. Its direct slot does not change when the assembly moves.
func (t WorkshopTemplate) Positions(template, child string) map[string]string {
	result := map[string]string{}
	for _, s := range t.Slots {
		if s.Template == template && s.Projects[child] != "" {
			result[s.Key] = s.Projects[child]
		}
	}
	return result
}

// Inherit fills missing defaults without changing either source. Named
// measurements and tasks are independently replaceable by stable key.
func (p PartDefaults) Inherit(parent PartDefaults) PartDefaults {
	p.Behavior = cmp.Or(p.Behavior, parent.Behavior)
	p.Icon = cmp.Or(p.Icon, parent.Icon)
	p.SpeedAttribute = cmp.Or(p.SpeedAttribute, parent.SpeedAttribute)
	p.RotationMeasurement = cmp.Or(p.RotationMeasurement, parent.RotationMeasurement)
	p.SourceGearType = cmp.Or(p.SourceGearType, parent.SourceGearType)
	p.QuantityAttribute = cmp.Or(p.QuantityAttribute, parent.QuantityAttribute)
	p.RemovalDefault = cmp.Or(p.RemovalDefault, parent.RemovalDefault)
	p.Ages = p.Ages || parent.Ages
	if p.Scopes == nil {
		p.Scopes = parent.Scopes
	}
	if p.MountsOn == nil {
		p.MountsOn = parent.MountsOn
	}
	if p.Metrics == nil {
		p.Metrics = parent.Metrics
	}
	if len(parent.Synonyms) > 0 {
		p.Synonyms = slices.Clone(p.Synonyms)
		for _, label := range parent.Synonyms {
			if !slices.ContainsFunc(p.Synonyms, func(existing Labels) bool { return maps.Equal(label, existing) }) {
				p.Synonyms = append(p.Synonyms, label)
			}
		}
	}
	p.Measurements = inheritNamed(p.Measurements, parent.Measurements, func(m MeasurementDefault) string { return m.Key })
	p.Tasks = inheritNamed(p.Tasks, parent.Tasks, func(t TaskDefault) string { return t.Key })
	return p
}

func inheritNamed[T any](items, base []T, key func(T) string) []T {
	if len(base) == 0 {
		return items
	}
	result := slices.Clone(items)
	for _, item := range base {
		if !slices.ContainsFunc(items, func(i T) bool { return key(i) == key(item) }) {
			result = append(result, item)
		}
	}
	return result
}
