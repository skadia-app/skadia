// Package catalog defines workshop defaults and validates the references
// shared by the schema generator and effective account catalogs.
package catalog

import (
	"cmp"
)

// PartDefaults are suggestions for a new instance.
type PartDefaults struct {
	Behavior string   `yaml:"behavior" json:"behavior,omitempty"`
	Icon     string   `yaml:"icon" json:"icon,omitempty"`
	Scopes   []string `yaml:"scopes" json:"scopes,omitempty"`
	// MountsOn names part types it also sits on directly, without a layout
	// that offers a position there, e.g. a chainring on crank arms.
	MountsOn          []string `yaml:"mounts_on" json:"mountsOn,omitempty"`
	QuantityAttribute string   `yaml:"quantity_attribute" json:"quantityAttribute,omitempty"`
	SourceGearType    string   `yaml:"source_gear_type" json:"sourceGearType,omitempty"`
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

// Inherit fills missing defaults without changing either source.
func (p PartDefaults) Inherit(parent PartDefaults) PartDefaults {
	p.Behavior = cmp.Or(p.Behavior, parent.Behavior)
	p.Icon = cmp.Or(p.Icon, parent.Icon)
	p.SourceGearType = cmp.Or(p.SourceGearType, parent.SourceGearType)
	p.QuantityAttribute = cmp.Or(p.QuantityAttribute, parent.QuantityAttribute)
	if p.Scopes == nil {
		p.Scopes = parent.Scopes
	}
	if p.MountsOn == nil {
		p.MountsOn = parent.MountsOn
	}
	return p
}
