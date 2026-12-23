package gear_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func TestPersonalCatalogIsAccountLocal(t *testing.T) {
	makeCatalog := func(label string) gear.AccountCatalog {
		t.Helper()
		value := gear.PersonalCatalog{
			GearTypes:      []gear.GearType{{Key: "personal.kayak", ParentKey: "watercraft.kayak", Labels: gear.LocalizedString{"en": "Custom kayak"}}},
			ComponentTypes: []gear.ComponentType{{Key: "personal.seat", ParentKey: "watercraft.seat", Labels: gear.LocalizedString{"en": label}}},
			Attributes:     []gear.Attribute{{Key: "personal.finish", ValueType: "enum", OptionSetKey: "personal.finishes", Labels: gear.LocalizedString{"en": "Finish"}}},
			OptionSets:     []gear.OptionSet{{Key: "personal.finishes", Options: []gear.OptionValue{{Key: "personal.matte", Labels: gear.LocalizedString{"en": "Matte"}}}}},
			ComponentOverrides: map[string]gear.ComponentOverride{
				"watercraft.seat": {AttributeKeys: []string{"personal.finish"}, AttributeDefaults: map[string]any{"personal.finish": "personal.matte"}},
			},
		}
		c, err := gear.MergePersonalCatalog(gear.Schema, value)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	first, second := makeCatalog("First"), makeCatalog("Second")
	for _, c := range []gear.AccountCatalog{first, second} {
		registry := c.WorkshopCatalog()
		seat, _ := registry.Templates["kayak"].Slot("seat")
		if !registry.Accepts(seat, "personal.seat") || registry.GearTypes["personal.kayak"].Scope != "water" {
			t.Fatal("inherited seat compatibility or equipment scope is missing")
		}
		vals := c.ComponentAttributes("personal.seat", nil)
		if vals["personal.finish"] != "personal.matte" || c.ValidateComponentAttributes("personal.seat", vals) != nil {
			t.Fatalf("invalid inherited defaults: %#v", vals)
		}
		if c.ValidateComponentAttributes("personal.seat", map[string]any{"personal.finish": "foreign"}) == nil {
			t.Fatal("accepted a value outside the account's option set")
		}
	}
	if first.ComponentTypes[len(first.ComponentTypes)-1].Labels["en"] != "First" ||
		second.ComponentTypes[len(second.ComponentTypes)-1].Labels["en"] != "Second" {
		t.Fatal("personal type names leaked across accounts")
	}
	if _, found := gear.Schema.WorkshopCatalog().ComponentTypes["personal.seat"]; found {
		t.Fatal("system catalog was modified")
	}
}

func TestPersonalCatalogPrecedence(t *testing.T) {
	system := gear.Schema
	system.ComponentTypes = slices.Clone(system.ComponentTypes)
	i := slices.IndexFunc(system.ComponentTypes, func(ct gear.ComponentType) bool { return ct.Key == "bike.air_shock" })
	system.ComponentTypes[i].Workshop = &gear.PartDefaults{Icon: "system_subtype_icon"}
	value := gear.PersonalCatalog{
		ComponentOverrides: map[string]gear.ComponentOverride{
			"bike.shock":     {Workshop: &gear.PartDefaults{Icon: "personal_icon"}, AttributeDefaults: map[string]any{"bike.shock_stroke_mm": "35"}},
			"bike.air_shock": {AttributeDefaults: map[string]any{"bike.shock_stroke_mm": "40"}},
		},
	}
	c, err := gear.MergePersonalCatalog(system, value)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := c.WorkshopCatalog().Part("bike.air_shock")
	if part.Icon != "personal_icon" || part.Behavior != "reusable" {
		t.Fatalf("incorrect workshop defaults: %+v", part)
	}
	if got := c.ComponentAttributes("bike.air_shock", nil)["bike.shock_stroke_mm"]; got != "40" {
		t.Fatalf("missing specific default: %v", got)
	}
	if got := c.ComponentAttributes("bike.air_shock", map[string]any{"bike.shock_stroke_mm": "45"})["bike.shock_stroke_mm"]; got != "45" {
		t.Fatalf("missing instance override: %v", got)
	}
}

func TestPersonalCatalogConflicts(t *testing.T) {
	cases := []struct {
		name, reason string
		personal     gear.PersonalCatalog
	}{
		{"system template", "personal key", gear.PersonalCatalog{Templates: []gear.WorkshopTemplate{{Key: "bike"}}}},
		{"system option", "personal key", gear.PersonalCatalog{OptionValues: map[string][]gear.OptionValue{"bike.frame_material": {{Key: "aluminum"}}}}},
		{"parent cycle", "cyclic", gear.PersonalCatalog{ComponentTypes: []gear.ComponentType{
			{Key: "personal.a", ParentKey: "personal.b", Labels: gear.LocalizedString{"en": "A"}},
			{Key: "personal.b", ParentKey: "personal.a", Labels: gear.LocalizedString{"en": "B"}},
		}}},
		{"removed reference", "unknown attribute", gear.PersonalCatalog{ComponentOverrides: map[string]gear.ComponentOverride{
			"watercraft.seat": {AttributeKeys: []string{"personal.removed"}},
		}}},
		{"incompatible unit", "measurement unit", gear.PersonalCatalog{ComponentOverrides: map[string]gear.ComponentOverride{
			"watercraft.seat": {Workshop: &gear.PartDefaults{Measurements: []gear.MeasurementDefault{
				{Key: "personal.wear", Labels: map[string]string{"en": "Wear"}, UnitGroup: "volume", Unit: "km", Direction: "increasing"},
			}}},
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gear.MergePersonalCatalog(gear.Schema, tc.personal)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected %q conflict, got %v", tc.reason, err)
			}
		})
	}
}

func TestPersonalConsumableKind(t *testing.T) {
	value := gear.PersonalCatalog{
		GearTypes: []gear.GearType{{
			Key: "personal.sealant_purchase", Scope: "bike", DefaultAssignmentRoleKey: "consumable",
			Labels: gear.LocalizedString{"en": "Sealant purchase"},
		}},
		ComponentTypes: []gear.ComponentType{{
			Key: "personal.sealant", ParentKey: "bike.tubeless_sealant", Labels: gear.LocalizedString{"en": "Sealant"},
			Workshop: &gear.PartDefaults{SourceGearType: "personal.sealant_purchase"},
		}},
	}
	account, err := gear.MergePersonalCatalog(gear.Schema, value)
	if err != nil {
		t.Fatal(err)
	}
	r := account.WorkshopCatalog()
	p, ok := r.Part("personal.sealant")
	if !ok || p.Behavior != "fill" || p.SourceGearType != "personal.sealant_purchase" || p.QuantityAttribute == "" {
		t.Fatalf("incomplete personal consumable: %+v", p)
	}
	value.GearTypes = nil
	if _, err := gear.MergePersonalCatalog(gear.Schema, value); err == nil {
		t.Fatal("accepted a definition that references a removed consumable")
	}
}

func TestWorkshopGearAttributeDefaults(t *testing.T) {
	c, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
		GearOverrides: map[string]gear.GearOverride{
			"bike": {AttributeDefaults: map[string]any{"bike.frame_material": "steel"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	values := c.GearAttributes("bike.road", nil)
	if values["bike.frame_material"] != "steel" || c.ValidateGearAttributes("bike.road", values) != nil {
		t.Fatalf("inherited gear defaults: %+v", values)
	}
}

// A stored row whose type is not a gear type (a part recorded as equipment
// and waiting for review) can still be saved without attribute values;
// values for it cannot be checked and stay rejected.
func TestGearAttributesOfUnknownStoredType(t *testing.T) {
	c, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{})
	if err != nil {
		t.Fatal(err)
	}
	if verr := c.ValidateGearAttributes("bike.chain", nil); verr != nil {
		t.Fatalf("empty attributes of a part type: %+v", verr)
	}
	if verr := c.ValidateGearAttributes("bike.chain", map[string]any{}); verr != nil {
		t.Fatalf("empty attribute map of a part type: %+v", verr)
	}
	if verr := c.ValidateGearAttributes("bike.chain", map[string]any{"bike.frame_material": "steel"}); verr == nil {
		t.Fatal("values for an unknown type accepted")
	}
}

// A field the catalog no longer offers stays valid, and an account can offer
// it again for its own parts.
func TestHiddenAttributeStaysValid(t *testing.T) {
	hidden := func(c gear.GearSchema) bool {
		i := slices.IndexFunc(c.ComponentTypes, func(ct gear.ComponentType) bool { return ct.Key == "bike.front_tire" })
		return slices.Contains(c.ComponentTypes[i].HiddenAttributeKeys, "position")
	}
	plain, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{})
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.ValidateComponentAttributes("bike.front_tire", map[string]any{"position": "front"}); err != nil || !hidden(plain.GearSchema) {
		t.Fatalf("stored position: %v", err)
	}
	own, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{ComponentOverrides: map[string]gear.ComponentOverride{
		"bike.front_tire": {AttributeKeys: []string{"position"}},
	}})
	if err != nil || hidden(own.GearSchema) || !hidden(gear.Schema) {
		t.Fatalf("own field is not offered, or the system catalog changed: %v", err)
	}
}
