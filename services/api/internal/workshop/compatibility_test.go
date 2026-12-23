package workshop

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// Gear without a layout of its own is checked against the layout of its type.
func TestCatalogLayoutChecksGearWithoutOne(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike.road",
		Numbers: map[string]float64{"bike.speeds": 12}, Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}}
	belted := bike
	belted.Options = map[string]string{"bike.drivetrain_type": "belt_drive"}
	part := func(typeKey string, speeds float64) AssemblyDefinition {
		d := AssemblyDefinition{Target: Target{PartTarget, "part"}, TypeKey: typeKey}
		if speeds > 0 {
			d.Numbers = map[string]float64{"bike.speeds": speeds}
		}
		return d
	}
	for name, tc := range map[string]struct {
		gear, part AssemblyDefinition
		slot, code string
	}{
		"fits":                      {bike, part("bike.chain", 12), "chain", ""},
		"other speed":               {bike, part("bike.chain", 11), "chain", "incompatibleSpeed"},
		"other speed, no position":  {bike, part("bike.chain", 11), "", "incompatibleSpeed"},
		"unknown speed":             {bike, part("bike.chain", 0), "chain", ""},
		"wrong position":            {bike, part("bike.pedals", 0), "chain", "incompatibleType"},
		"free position":             {bike, part("bike.pedals", 0), "box", ""},
		"several positions":         {bike, part("bike.tire", 0), "", ""},
		"excluded position":         {belted, part("bike.chain", 12), "chain", "excludedSlot"},
		"excluded without position": {belted, part("bike.chain", 12), "", "excludedSlot"},
	} {
		got := checkCatalogPlace(r, tc.gear, tc.part, tc.slot)
		if tc.code == "" && len(got) != 0 || tc.code != "" && (len(got) != 1 || got[0].Code != tc.code || !got[0].Blocking) {
			t.Errorf("%s = %+v", name, got)
		}
	}
	layout := r.Templates["bike"]
	bike.Template = &layout
	if got := checkCatalogPlace(r, bike, part("bike.chain", 11), "chain"); len(got) != 0 {
		t.Errorf("recorded layout checked twice = %+v", got)
	}
}

// A layout that has the position but excludes it offers nothing to choose.
func TestCompatibilityWithoutPositionNamesTheReason(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	layout := r.Templates["bike"]
	bike := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike.road", Template: &layout}
	chain := AssemblyDefinition{Target: Target{PartTarget, "chain"}, TypeKey: "bike.chain"}
	for drive, code := range map[string]string{"chain_derailleur": "chooseSlot", "belt_drive": "excludedSlot"} {
		bike.Options = map[string]string{"bike.drivetrain_type": drive}
		got := CheckCompatibility(r, bike, chain, "")
		if len(got) != 1 || got[0].Code != code || !got[0].Blocking || OffersPosition(r, bike, chain) != (code == "chooseSlot") {
			t.Errorf("%s = %+v", drive, got)
		}
	}
}

func TestAssemblyConditionalSlotAndBinding(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike := r.Templates["bike"]
	parent := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike.gravel", Template: &bike}
	part := AssemblyDefinition{Target: Target{PartTarget, "shock"}, TypeKey: "bike.shock"}
	for _, tc := range []struct {
		design, code string
		blocked      bool
	}{{"full_suspension", "", false}, {"", "optionalSlot", false}, {"hardtail", "excludedSlot", true}} {
		parent.Options = map[string]string{"bike.frame_design": tc.design}
		got := CheckCompatibility(r, parent, part, "shock")
		if tc.code == "" && len(got) != 0 || tc.code != "" && (len(got) != 1 || got[0].Code != tc.code || got[0].Blocking != tc.blocked) {
			t.Errorf("design %q = %+v", tc.design, got)
		}
	}
	shoe := AssemblyDefinition{Target: Target{GearTarget, "shoe"}, TypeKey: "shoes"}
	if got := CheckCompatibility(r, shoe, part, ""); len(got) == 0 || !got[0].Blocking {
		t.Fatalf("wrong scope %+v", got)
	}
}

// A part without an applied layout cannot check slots, but the catalog
// still knows where a part type belongs.
func TestAssemblyCompatibilityOfUntemplatedParts(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	tire := AssemblyDefinition{Target: Target{PartTarget, "tire"}, TypeKey: "bike.tire"}
	pedals := AssemblyDefinition{Target: Target{PartTarget, "pedals"}, TypeKey: "bike.pedals"}
	if got := CheckCompatibility(r, pedals, tire, ""); len(got) != 1 || got[0].Code != "incompatibleType" || got[0].Blocking {
		t.Fatalf("tyre on pedals = %+v", got)
	}
	wheel := AssemblyDefinition{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel"}
	if got := CheckCompatibility(r, wheel, tire, ""); len(got) != 0 {
		t.Fatalf("tyre on untemplated wheel = %+v", got)
	}
	// Parts that sit on another one without a layout of positions fit there too.
	for child, parents := range map[string][]string{
		"bike.chainring":        {"bike.crank_arms"},
		"bike.pedals":           {"bike.crank_arms"},
		"bike.power_meter":      {"bike.crank_arms"},
		"bike.front_brake_pads": {"bike.brake"},
		"bike.saddle":           {"bike.seatpost", "bike.dropper_post"},
	} {
		for _, parent := range parents {
			on, part := AssemblyDefinition{Target: Target{PartTarget, "on"}, TypeKey: parent}, AssemblyDefinition{Target: Target{PartTarget, "part"}, TypeKey: child}
			if got := CheckCompatibility(r, on, part, ""); len(got) != 0 {
				t.Errorf("%s on %s = %+v", child, parent, got)
			}
		}
	}
	// An applied layout still blocks a part it has no slot for.
	layout := r.Templates["bike.wheel"]
	wheel.Template = &layout
	if got := CheckCompatibility(r, wheel, pedals, ""); len(got) != 1 || got[0].Code != "incompatibleType" || !got[0].Blocking {
		t.Fatalf("pedals on templated wheel without slot = %+v", got)
	}
	if got := CheckCompatibility(r, wheel, pedals, "tire"); len(got) != 1 || got[0].Code != "incompatibleType" || !got[0].Blocking {
		t.Fatalf("pedals in tyre slot = %+v", got)
	}
	// A part type no layout places may sit anywhere.
	delete(r.Templates, "bike")
	frame := AssemblyDefinition{Target: Target{PartTarget, "frame"}, TypeKey: "bike.frame"}
	if got := CheckCompatibility(r, frame, pedals, ""); len(got) != 0 {
		t.Fatalf("unplaced part type = %+v", got)
	}
}
