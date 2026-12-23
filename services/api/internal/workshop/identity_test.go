package workshop

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func TestIdentityFreezesTechnicalData(t *testing.T) {
	c, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
		ComponentTypes:     []gear.ComponentType{{Key: "personal.chain", ParentKey: "bike.chain", Labels: gear.LocalizedString{"en": "Own chain"}}},
		ComponentOverrides: map[string]gear.ComponentOverride{"bike.chain": {AttributeDefaults: map[string]any{"bike.speeds": 11, "dimensions": "default"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := IdentityInput{
		Name: " Chain ", TypeKey: "personal.chain", Condition: "used", PresetGearTypeKey: "bike.road",
		Attributes:     map[string]any{"bike.speeds": 12},
		FreeFields:     []FreeField{{Key: "clearance", Label: "Clearance", Value: 1.75, UnitGroup: "length", Unit: "in"}},
		PreferredUnits: map[string]string{"length": "in"},
	}
	item, err := ResolveIdentity(c, Target{PartTarget, "chain"}, input)
	if err != nil {
		t.Fatal(err)
	}
	d := item.Definition
	if item.Name != "Chain" || item.Condition != "used" ||
		item.PresetGearTypeKey != "bike.road" || item.Attributes["dimensions"] != "default" ||
		d.Defaults.RotationMeasurement != "chain_elongation" || d.Numbers["bike.speeds"] != 12 ||
		!slices.Equal(d.TypePath, []string{"personal.chain", "bike.chain"}) {
		t.Fatalf("bad resolved data %+v", item)
	}
	input.FreeFields[0].Label = "changed"
	input.PreferredUnits["length"] = "mm"
	c.ComponentTypes[len(c.ComponentTypes)-1].Labels["en"] = "renamed"
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var saved Identity
	if err = json.Unmarshal(encoded, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Labels["en"] != "Own chain" || saved.Fields["dimensions"].ValueType != "string" ||
		saved.UnitGroups["length"].CanonicalUnit != "mm" ||
		saved.UnitGroups["percent"].CanonicalUnit != "%" ||
		saved.FreeFields[0].Label != "Clearance" || saved.PreferredUnits["length"] != "in" {
		t.Fatalf("snapshot changed %+v", saved)
	}
	legacy := LegacyDefinition(c, Target{PartTarget, "old"}, "personal.chain", "", map[string]any{"dimensions": "12"})
	if _, has := legacy.Numbers["bike.speeds"]; has || legacy.Template != nil || legacy.Defaults == nil {
		t.Fatalf("invented legacy values: %+v", legacy)
	}
}

func TestIdentityTemplateInputsAndSportDefaults(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	input := IdentityInput{TypeKey: "bike.road", Name: "Bike", TemplateKey: "bike",
		Attributes: map[string]any{"bike.drivetrain_type": "chain_derailleur", "bike.speeds": 12},
		Modifiers:  map[string]any{"is_electric": true},
	}
	bike, err := ResolveIdentity(c, Target{GearTarget, "bike"}, input)
	if err != nil {
		t.Fatal(err)
	}
	if bike.Condition != "new" || bike.Scope != "bike" || bike.Definition.Scope != "bike" ||
		bike.Definition.Options["bike.drivetrain_type"] != "chain_derailleur" || bike.Definition.Numbers["bike.speeds"] != 12 ||
		bike.Definition.Template.Key != "bike" || len(bike.ApplicableSportPredicates) == 0 ||
		len(bike.OptionSets["bike.drivetrain_type"].Options) == 0 {
		t.Fatalf("bad bike %+v", bike)
	}
	input.ApplicableSportPredicates = []gear.GearDefaultPredicate{}
	bike, err = ResolveIdentity(c, Target{GearTarget, "bike"}, input)
	if err != nil || bike.ApplicableSportPredicates == nil || len(bike.ApplicableSportPredicates) != 0 {
		t.Fatalf("explicit empty sport selection: %v, %v", bike.ApplicableSportPredicates, err)
	}
	input.Attributes["bike.drivetrain_type"] = "custom transmission"
	bike, err = ResolveIdentity(c, Target{GearTarget, "bike"}, input)
	if err != nil || bike.Attributes["bike.drivetrain_type"] != "custom transmission" || bike.Definition.Options["bike.drivetrain_type"] != "" {
		t.Fatalf("free text affected compatibility: %v, %v", bike.Definition.Options, err)
	}
	input.TemplateKey = ""
	if _, err := ResolveIdentity(c, Target{GearTarget, "bike"}, input); err == nil {
		t.Fatal("template fields leaked into the system type")
	}
}

func TestIdentityCustomEquipmentCategory(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	item, err := ResolveIdentity(c, Target{GearTarget, "tank"}, IdentityInput{TypeKey: "other", Scope: "diving", Name: "Tank", SubType: "Cylinder"})
	if err != nil || item.Scope != "diving" || item.Definition.Scope != "diving" || item.SubType != "Cylinder" {
		t.Fatalf("custom gear: %+v, %v", item, err)
	}
}

func TestIdentityRejectsInvalidInput(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	for _, tc := range []struct {
		kind  string
		input IdentityInput
	}{
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "  "}},
		{PartTarget, IdentityInput{TypeKey: "personal.foreign", Name: "A"}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", TemplateKey: "bike.wheel"}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", Condition: "retired"}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", PurchasedAt: "2026-02-29"}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", PresetGearTypeKey: "shoes"}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", Attributes: map[string]any{"bike.speeds": "12"}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", PreferredUnits: map[string]string{"length": "ml"}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", FreeFields: []FreeField{{Key: "dimensions", Label: "Extra", Value: "text"}}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", FreeFields: []FreeField{{Key: "a", Label: "Extra", Value: 1, UnitGroup: "volume", Unit: "mm"}}}},
		{GearTarget, IdentityInput{TypeKey: "bike.consumable.tire_sealant", Name: "A", TemplateKey: "bike"}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Scope: "shoes"}},
		{GearTarget, IdentityInput{TypeKey: "other", Name: "A", Scope: "missing"}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", TemplateKey: "bike.wheel"}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", TemplateKey: "bike", Attributes: map[string]any{"bike.drivetrain_type": true}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Modifiers: map[string]any{"is_indoor": "true"}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", Attributes: map[string]any{"gtin": "4006381333932"}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", Attributes: map[string]any{"gtin": 4006381333931.0}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", Attributes: map[string]any{"manufacturer_part_number": " CN-116"}}},
		{PartTarget, IdentityInput{TypeKey: "bike.chain", Name: "A", Attributes: map[string]any{"model_year": 2020}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Attributes: map[string]any{"model_year": 1899}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Attributes: map[string]any{"model_year": 2020.5}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Links: []Link{{URL: "ftp://shop.example/bike"}}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Links: []Link{{URL: "shop.example/bike"}}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Links: []Link{{URL: "https://shop.example/bike", Label: strings.Repeat("x", 81)}}}},
		{GearTarget, IdentityInput{TypeKey: "bike", Name: "A", Links: slices.Repeat([]Link{{URL: "https://shop.example/bike"}}, 11)}},
	} {
		if _, err := ResolveIdentity(c, Target{tc.kind, "id"}, tc.input); err == nil {
			t.Errorf("accepted %+v", tc.input)
		}
	}
}

// Every part and equipment type takes a trade item number and a
// manufacturer part number; equipment also takes a model year.
func TestIdentityCatalogAttributes(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	part, err := ResolveIdentity(c, Target{PartTarget, "chain"}, IdentityInput{TypeKey: "bike.chain", Name: "Chain",
		Attributes: map[string]any{"gtin": "4006381333931", "manufacturer_part_number": "CN-116"}})
	if err != nil {
		t.Fatal(err)
	}
	if part.Attributes["gtin"] != "4006381333931" || part.Fields["manufacturer_part_number"].ValueType != "string" {
		t.Fatalf("part attributes %+v", part)
	}
	bike, err := ResolveIdentity(c, Target{GearTarget, "bike"}, IdentityInput{TypeKey: "bike.road", Name: "Road",
		Attributes: map[string]any{"model_year": time.Now().Year() + 1, "gtin": "96385074"}})
	if err != nil {
		t.Fatal(err)
	}
	if bike.Attributes["model_year"] != float64(time.Now().Year()+1) {
		t.Fatalf("bike %+v", bike)
	}
	// A type default cannot carry an item's own numbers.
	if _, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
		ComponentOverrides: map[string]gear.ComponentOverride{"bike.chain": {AttributeDefaults: map[string]any{"gtin": "96385074"}}},
	}); err == nil {
		t.Fatal("accepted a trade item number as a type default")
	}
}

// Links are kept with the identity.
func TestIdentityLinks(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	links := []Link{{URL: "https://shop.example/bikes/road.html", Label: "Shop"}, {URL: "http://maker.example/manual"}}
	bike, err := ResolveIdentity(c, Target{GearTarget, "bike"}, IdentityInput{TypeKey: "bike.road", Name: "Road", Links: links})
	if err != nil {
		t.Fatal(err)
	}
	links[0].Label = "changed"
	if len(bike.Links) != 2 || bike.Links[0] != (Link{URL: "https://shop.example/bikes/road.html", Label: "Shop"}) || bike.Links[1].URL != "http://maker.example/manual" {
		t.Fatalf("links %+v", bike.Links)
	}
}

// An identity records only the replay defaults of a catalog type; display
// defaults come from today's catalog. Identities written with a complete
// block keep their recorded replay fields, and a type the catalog no longer
// knows keeps its recorded block.
func TestIdentityRecordsReplayDefaultsOnly(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	r := c.WorkshopCatalog()
	tire, err := ResolveIdentity(c, Target{PartTarget, "tire"}, IdentityInput{TypeKey: "bike.tire", Name: "Tire"})
	if err != nil {
		t.Fatal(err)
	}
	d := tire.Definition.Defaults
	if d == nil || d.Behavior != "reusable" || !slices.Equal(d.Scopes, []string{"bike"}) || d.Icon != "" || len(d.Measurements) != 0 || d.Ages {
		t.Fatalf("recorded defaults %+v", d)
	}
	live := tire.Definition.LiveDefaults(r).Defaults
	if live.Icon != "tire" || len(live.Measurements) != 1 || !live.Ages {
		t.Fatalf("live defaults %+v", live)
	}

	old := tire.Definition
	old.Defaults = &catalog.PartDefaults{Behavior: "set", Scopes: []string{"other"}, Icon: "old_icon", Metrics: []string{"duration"}}
	shown := old.LiveDefaults(r).Defaults
	if shown.Behavior != "set" || !slices.Equal(shown.Scopes, []string{"other"}) || shown.Icon != "tire" || !slices.Equal(shown.Metrics, live.Metrics) {
		t.Fatalf("old block shown as %+v", shown)
	}
	gone := old
	gone.TypeKey = "bike.retired_type"
	if kept := gone.LiveDefaults(r).Defaults; kept.Icon != "old_icon" || kept.Behavior != "set" {
		t.Fatalf("unknown type shown as %+v", kept)
	}

	personal, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
		ComponentTypes: []gear.ComponentType{{Key: "personal.tire", ParentKey: "bike.tire", Labels: gear.LocalizedString{"en": "Own tire"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	own, err := ResolveIdentity(personal, Target{PartTarget, "own"}, IdentityInput{TypeKey: "personal.tire", Name: "Own"})
	if err != nil {
		t.Fatal(err)
	}
	if own.Definition.Defaults.Icon != "tire" || len(own.Definition.Defaults.Measurements) != 1 {
		t.Fatalf("personal type lost its defaults %+v", own.Definition.Defaults)
	}
}

func TestIdentityKeepsOneSerialNumber(t *testing.T) {
	c := gear.AccountCatalog{GearSchema: gear.Schema}
	for _, tc := range []struct {
		target Target
		input  IdentityInput
		stored any
	}{
		{Target{GearTarget, "tank"}, IdentityInput{TypeKey: "dive_tank", Name: "Tank", Attributes: map[string]any{"serial_number": "T1"}}, "T1"},
		{Target{PartTarget, "wheel"}, IdentityInput{TypeKey: "bike.wheel", Name: "Wheel", SerialNumber: "T1", Attributes: map[string]any{"serial_number": "T1"}}, nil},
	} {
		item, err := ResolveIdentity(c, tc.target, tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if _, doubled := item.Attributes["serial_number"]; doubled || item.SerialNumber != "T1" {
			t.Errorf("%s: %+v", tc.target.Kind, item.IdentityInput)
		}
		if got := item.RecordAttributes(tc.target)["serial_number"]; got != tc.stored {
			t.Errorf("%s: stored attribute %v", tc.target.Kind, got)
		}
		if tc.input.Attributes["serial_number"] != "T1" {
			t.Errorf("%s: input changed", tc.target.Kind)
		}
	}
	two := IdentityInput{TypeKey: "bike.wheel", Name: "Wheel", SerialNumber: "A", Attributes: map[string]any{"serial_number": "B"}}
	if _, err := ResolveIdentity(c, Target{PartTarget, "wheel"}, two); err == nil {
		t.Error("accepted two serial numbers")
	}
	if two.SerialNumber != "A" || two.Attributes["serial_number"] != "B" {
		t.Errorf("changed the recorded numbers: %+v", two)
	}
}

func TestConfirmedReviewStates(t *testing.T) {
	for review, want := range map[string]bool{ReviewNone: true, ReviewConfirmed: true, ReviewPending: false, ReviewRejected: false, ReviewConverted: false, "": false} {
		if Confirmed(review) != want {
			t.Errorf("%q: %v", review, !want)
		}
	}
}

func TestRecordedTemplateStaysWithItsItem(t *testing.T) {
	own := catalog.WorkshopTemplate{Key: "personal.disc", ComponentType: "bike.wheel", AttributeKeys: []string{"bike.speeds"}}
	c, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{})
	if err != nil {
		t.Fatal(err)
	}
	wheel, other := Target{PartTarget, "wheel"}, Target{PartTarget, "other"}
	recorded := Identity{Definition: AssemblyDefinition{Target: wheel, TypeKey: "bike.wheel", Template: &own}}
	p := Projection{versions: map[Target][]identityVersion{wheel: {{identity: &recorded}, {identity: &Identity{}}}}}
	input := IdentityInput{TypeKey: "bike.wheel", TemplateKey: own.Key, Name: "Wheel", Attributes: map[string]any{"bike.speeds": 12}}
	resolve := func(c gear.AccountCatalog, target Target, input IdentityInput) (Identity, error) {
		return ResolveIdentity(p.WithRecorded(c, target, input), target, input)
	}
	if item, err := resolve(c, wheel, input); err != nil || item.Definition.Template.Key != own.Key {
		t.Fatalf("removed template: %+v, %v", item, err)
	}
	if _, err := resolve(c, other, input); err == nil {
		t.Fatal("another part took up a removed template")
	}
	if _, known := c.WorkshopCatalog().Templates[own.Key]; known {
		t.Fatal("changed the catalog of the account")
	}
	current := own
	current.Metrics = []string{"distance_m"}
	if item, err := resolve(c.With(func(s *gear.GearSchema) { s.Templates = append(s.Templates, current) }), wheel, input); err != nil || len(item.Definition.Template.Metrics) != 1 {
		t.Fatalf("the catalog's version comes first: %+v, %v", item, err)
	}
}

func TestRecordedDefinitionsStayWithTheirItem(t *testing.T) {
	own, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
		Attributes:     []gear.Attribute{{Key: "personal.note", Labels: gear.LocalizedString{"en": "Note"}, ValueType: "string"}},
		ComponentTypes: []gear.ComponentType{{Key: "personal.wheel", Labels: gear.LocalizedString{"en": "Own wheel"}, ParentKey: "bike.wheel", AttributeKeys: []string{"personal.note"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wheel := Target{PartTarget, "wheel"}
	input := IdentityInput{TypeKey: "personal.wheel", Name: "Wheel", Attributes: map[string]any{"personal.note": "blue"}}
	recorded, err := ResolveIdentity(own, wheel, input)
	if err != nil {
		t.Fatal(err)
	}
	p := Projection{versions: map[Target][]identityVersion{wheel: {{identity: &recorded}}}}
	c := gear.NewAccountCatalog(gear.Schema)

	// Another type does not take the field over.
	input.TypeKey = "bike.wheel"
	if _, err := ResolveIdentity(p.WithRecorded(c, wheel, input), wheel, input); err == nil {
		t.Fatal("the field of a removed type reached another type")
	}
	input.Attributes = nil
	if _, err := ResolveIdentity(p.WithRecorded(c, wheel, input), wheel, input); err != nil {
		t.Fatalf("cannot leave a removed type: %v", err)
	}

	read := p.WithRecordedTypes(c)
	i := slices.IndexFunc(read.ComponentTypes, func(t gear.ComponentType) bool { return t.Key == "personal.wheel" })
	if i < 0 || read.ComponentTypes[i].Labels["en"] != "Own wheel" || !catalog.IsA(read.WorkshopCatalog().ComponentTypes, "personal.wheel", "bike.wheel") {
		t.Fatalf("the inventory does not know the removed type: %d", i)
	}
	if _, known := c.WorkshopCatalog().ComponentTypes["personal.wheel"]; known || len(c.ComponentTypes) != len(gear.Schema.ComponentTypes) {
		t.Fatal("changed the catalog of the account")
	}
}

func TestFieldsInUse(t *testing.T) {
	account := func(kind, unit string, options ...string) gear.AccountCatalog {
		set := gear.OptionSet{Key: "personal.colors"}
		for _, key := range options {
			set.Options = append(set.Options, gear.OptionValue{Key: "personal." + key, Labels: gear.LocalizedString{"en": key}})
		}
		note := gear.Attribute{Key: "personal.note", Labels: gear.LocalizedString{"en": kind + unit}, ValueType: kind}
		if kind == "enum" {
			note.OptionSetKey = set.Key
		}
		if unit != "" {
			note.UnitGroup, note.AllowedUnits = "length", []string{unit}
		}
		c, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
			OptionSets:     []gear.OptionSet{set},
			Attributes:     []gear.Attribute{note},
			ComponentTypes: []gear.ComponentType{{Key: "personal.wheel", Labels: gear.LocalizedString{"en": "Own"}, ParentKey: "bike.wheel", AttributeKeys: []string{note.Key}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	millimetres := map[string]any{"value": 4.0, "unit": "mm"}
	for name, tc := range map[string]struct {
		before, after gear.AccountCatalog
		value         any
		refused       bool
	}{
		"another kind":     {account("string", ""), account("number", ""), "blue", true},
		"a wider kind":     {account("enum", "", "red", "blue"), account("string", ""), "personal.blue", false},
		"never filled in":  {account("string", ""), account("number", ""), nil, false},
		"a removed option": {account("enum", "", "red", "blue"), account("enum", "", "red"), "personal.blue", false},
		"a removed unit":   {account("unit_number", "mm"), account("unit_number", "cm"), millimetres, true},
		"unchanged":        {account("string", ""), account("string", ""), "blue", false},
	} {
		wheel := Target{PartTarget, "wheel"}
		input := IdentityInput{TypeKey: "personal.wheel", Name: "Wheel"}
		if tc.value != nil {
			input.Attributes = map[string]any{"personal.note": tc.value}
		}
		item, err := ResolveIdentity(tc.before, wheel, input)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p := Projection{versions: map[Target][]identityVersion{wheel: {{identity: &item}}}}
		got := p.FieldsInUse(tc.before, tc.after)
		if refused := len(got) == 1 && got[0] == (FieldUse{"personal.note", wheel}); refused != tc.refused || len(got) > 1 {
			t.Errorf("%s: %+v", name, got)
		}
		// Exactly the changes that would lock the item are refused.
		if _, err := ResolveIdentity(p.WithRecorded(tc.after, wheel, input), wheel, input); (err != nil) != tc.refused {
			t.Errorf("%s: editing the item: %v", name, err)
		}
	}
}
