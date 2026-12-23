package workshop

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// AssemblyDefinition replaces a target's complete technical snapshot at a
// boundary. The caller supplies trusted applied templates and, for mutable
// types, resolved defaults and ancestor keys from the same catalog version.
// Options and Numbers use attribute keys, never display labels or free text.
type AssemblyDefinition struct {
	Role              string                    `json:"role,omitempty"`
	PresetGearTypeKey string                    `json:"presetGearTypeKey,omitempty"`
	Target            Target                    `json:"target"`
	TypeKey           string                    `json:"typeKey"`
	TypePath          []string                  `json:"typePath,omitempty"`
	Scope             string                    `json:"scope,omitempty"`
	Defaults          *catalog.PartDefaults     `json:"defaults,omitempty"`
	Template          *catalog.WorkshopTemplate `json:"template,omitempty"`
	Options           map[string]string         `json:"options,omitempty"`
	Numbers           map[string]float64        `json:"numbers,omitempty"`
}

// FrozenDefaults is the part of a type's defaults an identity records in the
// journal. Replay depends on behavior, quantity and source gear type
// (consumption), scopes and speed attribute (fit checks) and the rotation
// measurement (rotation eligibility); they keep the meaning they had when
// the entry was written. Display and suggestion defaults (icon, synonyms,
// metrics, ages, removal default, measurements, tasks) are read live from the
// catalog, so catalog updates reach existing parts. A personal type keeps its
// complete defaults, since the account may delete the type later.
func FrozenDefaults(typeKey string, d catalog.PartDefaults) catalog.PartDefaults {
	if catalog.IsPersonal(typeKey) {
		return d
	}
	return catalog.PartDefaults{
		Behavior: d.Behavior, Scopes: d.Scopes, QuantityAttribute: d.QuantityAttribute, SourceGearType: d.SourceGearType,
		SpeedAttribute: d.SpeedAttribute, RotationMeasurement: d.RotationMeasurement,
	}
}

// LiveDefaults completes the recorded defaults of a part with the display and
// suggestion defaults of the current catalog. The recorded replay fields win;
// a type the catalog no longer knows keeps everything it recorded. Identities
// written before only replay fields were recorded carry a complete block; its
// replay fields keep their recorded values the same way.
func (d AssemblyDefinition) LiveDefaults(r catalog.Registry) AssemblyDefinition {
	if d.Target.Kind != PartTarget {
		return d
	}
	live, ok := r.Part(d.TypeKey)
	if !ok {
		return d
	}
	if f := d.Defaults; f != nil {
		live.Behavior, live.Scopes, live.QuantityAttribute, live.SourceGearType = f.Behavior, f.Scopes, f.QuantityAttribute, f.SourceGearType
		live.SpeedAttribute, live.RotationMeasurement = f.SpeedAttribute, f.RotationMeasurement
	}
	d.Defaults = &live
	return d
}

func (d AssemblyDefinition) allowsScope(scope string) bool {
	return d.Defaults == nil || len(d.Defaults.Scopes) == 0 || scope == "" || slices.Contains(d.Defaults.Scopes, scope)
}
