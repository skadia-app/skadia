package workshop

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func replayChanges(r catalog.Registry, changes []AssemblyChange) (AssemblyHistory, error) {
	return replayAssemblies(r, r, changes, map[Target]AssemblyDefinition{}, nil, nil)
}

func TestAssemblyCompatibilityAtEveryBoundary(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	r.AddComponentType("custom.drive", catalog.Type{ParentKey: "bike.chain"})
	bike := r.Templates["bike"]
	parent := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike.road", Template: &bike, Numbers: map[string]float64{"bike.speeds": 12}, Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}}
	part := AssemblyDefinition{Target: Target{PartTarget, "chain"}, TypeKey: "custom.drive"}
	if got := CheckCompatibility(r, parent, part, "chain"); len(got) != 1 || got[0].Blocking || got[0].Code != "unknownSpeed" {
		t.Fatalf("unknown speeds = %+v", got)
	}
	part.Numbers = map[string]float64{"bike.speeds": 12}
	if got := CheckCompatibility(r, parent, part, "chain"); len(got) != 0 {
		t.Fatal(got)
	}
	before := part
	before.Numbers = map[string]float64{"bike.speeds": 11}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	start := AssemblyChange{ID: "start", At: at, Moves: []Move{{PartID: "chain", GearID: "bike", Slot: "chain"}}, Definitions: []AssemblyDefinition{parent, part}}
	change := AssemblyChange{ID: "intermediate", At: at, Order: 1, Definitions: []AssemblyDefinition{before}}
	restore := AssemblyChange{ID: "end", At: at, Order: 2, Definitions: []AssemblyDefinition{part}}
	h, err := replayChanges(r, []AssemblyChange{start, restore, change})
	if err != nil || !h.Blocked() || len(h.Issues) != 1 || h.Issues[0].ChangeID != "intermediate" || h.Issues[0].Code != "incompatibleSpeed" {
		t.Fatalf("issues %+v, %v", h.Issues, err)
	}
	// A prescribed position cannot be evaded by omitting the slot.
	start.Moves[0].Slot = ""
	h, err = replayChanges(r, []AssemblyChange{start})
	if err != nil || !h.Blocked() {
		t.Fatalf("missing position %+v, %v", h.Issues, err)
	}
}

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

// Inside an assembly the equipment outside decides by its type and area.
func TestOuterGearIssue(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike.gravel", Scope: "bike"}
	sensor := AssemblyDefinition{Target: Target{GearTarget, "sensor"}, TypeKey: "sensor", Role: "sensor"}
	part := func(preset string) AssemblyDefinition {
		return AssemblyDefinition{Target: Target{PartTarget, "tire"}, TypeKey: "bike.tire", PresetGearTypeKey: preset}
	}
	for name, tc := range map[string]struct {
		gear, part AssemblyDefinition
		code       string
	}{
		"no preset":              {bike, part(""), ""},
		"same type":              {bike, part("bike.gravel"), ""},
		"type above":             {bike, part("bike"), ""},
		"other type":             {bike, part("bike.mtb"), "incompatiblePreset"},
		"single item":            {sensor, part(""), "invalidParent"},
		"single item and preset": {sensor, part("bike"), "invalidParent"},
	} {
		if got := outerGearIssue(r, tc.gear, tc.part); got != tc.code {
			t.Errorf("%s = %q, want %q", name, got, tc.code)
		}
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

func TestAssemblyProjectionUsesAppliedVersionAndPreservesUsage(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	root, wheel := r.Templates["bike"], r.Templates["bike.wheel"]
	delete(r.Templates, "bike")
	delete(r.Templates, "bike.wheel")
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	start := AssemblyChange{ID: "start", At: at, Moves: []Move{{PartID: "tire", GearID: "bike", Slot: "tire_front"}}, Definitions: []AssemblyDefinition{
		{Target: Target{GearTarget, "bike"}, TypeKey: "bike", Template: &root},
		{Target: Target{PartTarget, "tire"}, TypeKey: "bike.front_tire"},
		{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel", Template: &wheel},
	}}
	nest := AssemblyChange{ID: "nest", At: at.Add(time.Hour), Moves: []Move{{PartID: "tire", ParentID: "wheel", Slot: "tire"}, {PartID: "wheel", GearID: "bike", Slot: "wheel_front"}}}
	move := AssemblyChange{ID: "move", At: at.Add(2 * time.Hour), Moves: []Move{{PartID: "wheel", GearID: "bike", Slot: "wheel_rear"}}}
	h, err := replayChanges(r, []AssemblyChange{start, nest, move})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	spans := slices.DeleteFunc(slices.Clone(h.Timeline.Effective), func(s Span) bool { return s.PartID != "tire" })
	if len(spans) != 2 || spans[0].Position != "tire_front" || spans[1].Position != "tire_rear" || !spans[0].End.Equal(move.At) || !spans[0].Start.Equal(at) {
		t.Fatalf("tire = %+v", spans)
	}
	if nest.Moves[0].Positions != nil || nest.Moves[0].Exclusive {
		t.Fatal("mutated caller's move")
	}
	collision := AssemblyChange{ID: "collision", At: move.At, Order: 1, Moves: []Move{{PartID: "second", GearID: "bike", Slot: "tire_rear"}}, Definitions: []AssemblyDefinition{{Target: Target{PartTarget, "second"}, TypeKey: "bike.tire"}}}
	h, err = replayChanges(r, []AssemblyChange{start, nest, move, collision})
	if err != nil || h.Blocked() || len(h.displaced) != 1 || h.displaced[0].part != "tire" {
		t.Fatalf("a direct mounting at a projected position: %v %+v %+v", err, h.Issues, h.displaced)
	}
	if slices.ContainsFunc(h.Timeline.Direct, func(s DirectSpan) bool { return s.PartID == "tire" && s.End.IsZero() }) {
		t.Fatalf("overlapping direct and projected slots: %+v", h.Timeline.Direct)
	}
}

func TestAssemblyLegacyConflictIsVisibleUntilChanged(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike := r.Templates["bike"]
	start := AssemblyChange{Legacy: true, ID: "baseline", At: time.Unix(1, 0), Moves: []Move{{PartID: "other", GearID: "bike", Slot: "historical"}}, Definitions: []AssemblyDefinition{
		{Target: Target{GearTarget, "bike"}, TypeKey: "bike", Template: &bike},
		{Target: Target{PartTarget, "other"}, TypeKey: "unknown"},
	}}
	h, err := replayChanges(r, []AssemblyChange{start})
	if err != nil || h.Blocked() || len(h.Issues) == 0 || len(h.Timeline.Direct) != 1 {
		t.Fatalf("legacy = %+v, %v", h, err)
	}
	move := AssemblyChange{ID: "move", At: time.Unix(2, 0), Moves: []Move{{PartID: "other", GearID: "bike", Slot: "chain"}}}
	h, err = replayChanges(r, []AssemblyChange{start, move})
	if err != nil || !h.Blocked() {
		t.Fatalf("new move %+v, %v", h.Issues, err)
	}
}

func TestAssemblyRechecksProjectedSlotWhenRootChanges(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	root, wheel := r.Templates["bike"], r.Templates["bike.wheel"]
	bike := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike", Template: &root, Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}}
	start := AssemblyChange{ID: "start", At: time.Unix(1, 0), Moves: []Move{
		{PartID: "cassette", ParentID: "wheel", Slot: "cassette"},
		{PartID: "wheel", GearID: "bike", Slot: "wheel_rear"},
	}, Definitions: []AssemblyDefinition{
		bike,
		{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel", Template: &wheel},
		{Target: Target{PartTarget, "cassette"}, TypeKey: "bike.cassette"},
	}}
	bike.Options = map[string]string{"bike.drivetrain_type": "belt_drive"}
	change := AssemblyChange{ID: "drive", At: time.Unix(2, 0), Definitions: []AssemblyDefinition{bike}}
	h, err := replayChanges(r, []AssemblyChange{change, start})
	if err != nil || !slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool {
		return i.ChangeID == "drive" && i.Slot == "drivetrain" && i.Code == "excludedSlot" && i.Blocking
	}) {
		t.Fatalf("projected condition %+v %v", h.Issues, err)
	}
}

func TestAssemblyStoredParentAllowsMultipleButRejectsAlternative(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	wheel := r.Templates["bike.wheel"]
	start := AssemblyChange{ID: "start", At: time.Unix(1, 0), Moves: []Move{
		{PartID: "first", ParentID: "wheel", Slot: "individual_spoke"},
		{PartID: "second", ParentID: "wheel", Slot: "individual_spoke"},
	}, Definitions: []AssemblyDefinition{
		{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel", Template: &wheel},
		{Target: Target{PartTarget, "first"}, TypeKey: "bike.individual_spoke"},
		{Target: Target{PartTarget, "second"}, TypeKey: "bike.individual_spoke"},
		{Target: Target{PartTarget, "set"}, TypeKey: "bike.spoke"},
	}}
	h, err := replayChanges(r, []AssemblyChange{start})
	if err != nil || h.Blocked() || len(h.Timeline.Direct) != 2 {
		t.Fatalf("multiple %+v %v", h, err)
	}
	add := AssemblyChange{ID: "add", At: time.Unix(2, 0), Moves: []Move{{PartID: "set", ParentID: "wheel", Slot: "spoke"}}}
	h, err = replayChanges(r, []AssemblyChange{start, add})
	if err != nil || !h.Blocked() || h.Issues[0].Code != "exclusiveAlternative" {
		t.Fatalf("alternative %+v %v", h.Issues, err)
	}
}

// Legacy parts carry no layout. A fill recorded inside such a part needs no
// slot check, a fill recorded on the equipment itself stays a review point,
// and a new move into a part without a layout is still rejected. As at a
// takeover, the definitions precede the baseline.
func TestAssemblyLegacyFillWithoutLayout(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	initial := func() map[Target]AssemblyDefinition {
		defs := map[Target]AssemblyDefinition{}
		for _, d := range []AssemblyDefinition{
			{Target: Target{GearTarget, "bike"}, TypeKey: "bike"},
			{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel"},
			{Target: Target{PartTarget, "fill"}, TypeKey: "bike.tubeless_sealant"},
			{Target: Target{PartTarget, "loose"}, TypeKey: "bike.tubeless_sealant"},
		} {
			defs[d.Target] = d.resolve(r)
		}
		return defs
	}
	baseline := AssemblyChange{Legacy: true, ID: "baseline", At: time.Unix(1, 0), Moves: []Move{
		{PartID: "wheel", GearID: "bike", Slot: "wheel_front"},
		{PartID: "fill", ParentID: "wheel", Slot: "sealant"},
		{PartID: "loose", GearID: "bike", Slot: "sealant_front"},
	}}
	h, err := replayAssemblies(r, r, []AssemblyChange{baseline}, initial(), nil, nil)
	if err != nil || h.Blocked() || slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool { return i.PartID != "loose" }) ||
		!slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool { return i.PartID == "loose" && i.Code == "fillRequiresAssembly" }) {
		t.Fatalf("legacy fills = %+v, %v", h.Issues, err)
	}
	move := AssemblyChange{ID: "move", At: time.Unix(2, 0), Moves: []Move{{PartID: "loose", ParentID: "wheel", Slot: "second_sealant"}}}
	h, err = replayAssemblies(r, r, []AssemblyChange{baseline, move}, initial(), nil, nil)
	if err != nil || !slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool {
		return i.ChangeID == "move" && i.PartID == "loose" && i.Code == "fillRequiresAssembly" && i.Blocking
	}) {
		t.Fatalf("new fill move = %+v, %v", h.Issues, err)
	}
	// In a wheel that received its layout only the fill's position is open.
	defs := initial()
	wheel := defs[Target{PartTarget, "wheel"}]
	layout := r.Templates["bike.wheel"]
	wheel.Template = &layout
	defs[wheel.Target] = wheel
	unplaced := baseline
	unplaced.Moves = []Move{{PartID: "wheel", GearID: "bike", Slot: "wheel_front"}, {PartID: "fill", ParentID: "wheel"}}
	h, err = replayAssemblies(r, r, []AssemblyChange{unplaced}, defs, nil, nil)
	if err != nil || h.Blocked() || len(h.Issues) != 1 || h.Issues[0].Code != "chooseSlot" || h.Issues[0].PartID != "fill" {
		t.Fatalf("unplaced fill in laid out wheel = %+v, %v", h.Issues, err)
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
		"bike.power_meter":      {"bike.crank_arms", "bike.crank_arm"},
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
	// A legacy child keeps its parent; the takeover only warns.
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mount := AssemblyChange{ID: "legacy", At: at, Moves: []Move{{PartID: "pedals", ParentID: "wheel"}, {PartID: "wheel", GearID: "bike"}}, Legacy: true,
		Definitions: []AssemblyDefinition{wheel, pedals, {Target: Target{GearTarget, "bike"}, TypeKey: "bike"}}}
	h, err := replayChanges(r, []AssemblyChange{mount})
	if err != nil || h.Blocked() || !slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool { return i.Code == "incompatibleType" }) {
		t.Fatalf("legacy child %+v, %v", h.Issues, err)
	}
	mount.Legacy = false
	if h, err = replayChanges(r, []AssemblyChange{mount}); err != nil || !h.Blocked() {
		t.Fatalf("new child %+v, %v", h.Issues, err)
	}
	// A part type no layout places may sit anywhere.
	delete(r.Templates, "bike")
	frame := AssemblyDefinition{Target: Target{PartTarget, "frame"}, TypeKey: "bike.frame"}
	if got := CheckCompatibility(r, frame, pedals, ""); len(got) != 0 {
		t.Fatalf("unplaced part type = %+v", got)
	}
}

// A legacy wheel gets the wheel layout when its children have a place in
// it; a legacy bike with a rotation gets the bike layout for any known
// children, and one with a recorded slot the layout lacks keeps none.
func TestInferLegacyTemplates(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	def := func(kind, id, typeKey string) AssemblyDefinition {
		return baseDefinition(r, Target{kind, id}, typeKey, "")
	}
	defs := map[Target]AssemblyDefinition{}
	for _, d := range []AssemblyDefinition{def(GearTarget, "bike", "bike.road"), def(PartTarget, "w1", "bike.wheel"), def(PartTarget, "w2", "bike.wheel"),
		def(PartTarget, "tire", "bike.tire"), def(PartTarget, "pedals", "bike.pedals"), def(PartTarget, "chain", "bike.chain")} {
		defs[d.Target] = d
	}
	items := []LegacyItem{
		{Target: Target{PartTarget, "w1"}, GearID: "bike", State: "active"},
		{Target: Target{PartTarget, "w2"}, GearID: "bike", State: "active"},
		{Target: Target{PartTarget, "tire"}, GearID: "bike", ParentID: "w1", State: "active"},
		{Target: Target{PartTarget, "pedals"}, GearID: "bike", ParentID: "w2", State: "active"},
		{Target: Target{PartTarget, "chain"}, GearID: "bike", State: "active"},
	}
	got := InferLegacyTemplates(r, defs, items, []LegacyRotation{{ID: "g", GearID: "bike"}})
	if !slices.Equal(got, []LegacyTemplate{{Target{GearTarget, "bike"}, "bike"}, {Target{PartTarget, "w1"}, "bike.wheel"}}) ||
		defs[Target{PartTarget, "w1"}].Template == nil || defs[Target{PartTarget, "w2"}].Template != nil || defs[Target{PartTarget, "tire"}].Template != nil {
		t.Fatalf("templates %+v", got)
	}
	defs[Target{GearTarget, "bike"}] = def(GearTarget, "bike", "bike.road")
	items[4].Slot = "drive"
	if got := InferLegacyTemplates(r, defs, items, []LegacyRotation{{ID: "g", GearID: "bike"}}); len(got) != 0 || defs[Target{GearTarget, "bike"}].Template != nil {
		t.Fatalf("legacy slot %+v", got)
	}
	items[4].Slot = ""
	if got := InferLegacyTemplates(r, defs, items, nil); len(got) != 0 {
		t.Fatalf("gear without rotation %+v", got)
	}
}
