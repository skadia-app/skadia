package workshop

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func TestCrankArmPersonalLayout(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	set := baseDefinition(r, Target{PartTarget, "set"}, "bike.crank_arms", "")
	arm := baseDefinition(r, Target{PartTarget, "arm"}, "bike.crank_arm", "")
	if slots := BikeSlots(r, set); len(slots) != 2 || slots[0].Key != BikeArmLeft || slots[1].Key != BikeArmRight {
		t.Fatal(slots)
	}
	set.Template = &catalog.WorkshopTemplate{Key: "personal.layout", ComponentType: set.TypeKey, Slots: []catalog.WorkshopSlot{{Key: BikeArmRight, ComponentType: arm.TypeKey, Multiple: true}}}
	if _, ok := BikePlace(r, set, arm, BikeArmRight, ""); ok {
		t.Fatal("local name incorrectly inferred a side")
	}
	if pos, ok := BikePlace(r, set, arm, BikeArmRight, BikeArmLeft); !ok || pos != BikeArmLeft {
		t.Fatal("explicit side rejected")
	}
	frame := baseDefinition(r, Target{PartTarget, "frame"}, "bike.frame", "")
	frame.Template = set.Template
	if _, ok := BikePlace(r, frame, arm, BikeArmRight, BikeArmRight); ok {
		t.Fatal("template bypassed crankset requirement")
	}
	p := Projection{Definitions: map[Target]AssemblyDefinition{set.Target: set, arm.Target: arm}}
	spare := arm
	spare.Target.ID = "spare"
	p.Definitions[spare.Target] = spare
	p.Timeline.Direct = []DirectSpan{{PartID: "arm", ParentID: "set", Slot: BikeArmRight, BikePosition: BikeArmLeft, Start: usageAt(0)}, {PartID: "spare", ParentID: "set", Slot: BikeArmRight, BikePosition: BikeArmRight, Start: usageAt(0)}}
	if len(BikeConflicts(r, Projection{}, p)) != 0 {
		t.Fatal("opposite sides conflict")
	}
	p.Timeline.Direct[1].Slot = "another"
	p.Timeline.Direct[1].BikePosition = BikeArmLeft
	if len(BikeConflicts(r, Projection{}, p)) != 1 {
		t.Fatal("duplicate left arm in storage")
	}
}

func TestCrankUsageAtExchange(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	defs := []AssemblyDefinition{baseDefinition(r, Target{GearTarget, "bike"}, "bike.road", "bike")}
	for _, p := range []struct{ id, key string }{{"set", "bike.crank_arms"}, {"old", "bike.crank_arm"}, {"next", "bike.crank_arm"}, {"right", "bike.crank_arm"}, {"stay", "bike.power_meter"}, {"take", "bike.power_meter"}} {
		defs = append(defs, baseDefinition(r, Target{PartTarget, p.id}, p.key, ""))
	}
	arm := func(id, side string) Move {
		return Move{PartID: id, ParentID: "set", Slot: side, BikePosition: side, PositionReason: "mount"}
	}
	set := Move{PartID: "set", GearID: "bike", Slot: BikeCrank, BikePosition: BikeCrank, PositionReason: "mount"}
	initial := AssemblyChange{ID: "start", At: usageAt(0), Definitions: defs, Moves: []Move{set, arm("old", BikeArmLeft), arm("right", BikeArmRight), {PartID: "stay", ParentID: "old"}, {PartID: "take", ParentID: "old"}}}
	swap := AssemblyChange{ID: "swap", At: usageAt(2), Moves: []Move{{PartID: "old", PositionReason: "storage", CrankStorage: true}, arm("next", BikeArmLeft), {PartID: "take", ParentID: "next"}}}
	off := AssemblyChange{ID: "off", At: usageAt(3), Moves: []Move{{PartID: "set", PositionReason: "storage", CrankStorage: true}}}
	back := AssemblyChange{ID: "back", At: usageAt(3), Order: 1, Moves: []Move{set}}
	h, err := replayChanges(r, []AssemblyChange{initial, swap, off, back})
	if err != nil || h.Blocked() {
		t.Fatalf("assembly %v %+v", err, h.Issues)
	}
	uses, err := ResolveUsage([]Assignment{usageRow("first", "bike", 1, 40000), usageRow("second", "bike", 2, 15000)}, h.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, u := range uses {
		if u.Target.Kind == PartTarget {
			got[u.Target.ID] += u.Reading(DistanceM).Value
		}
	}
	if !maps.Equal(got, map[string]float64{"set": 55000, "old": 40000, "next": 15000, "right": 55000, "stay": 40000, "take": 55000}) {
		t.Fatal(got)
	}
	for _, id := range []string{"set", "next", "right", "take"} {
		if h.Timeline.ContinuesAt(id, usageAt(3), true) {
			t.Errorf("%s crossed explicit storage", id)
		}
	}
	for _, d := range h.Timeline.Direct {
		if d.PartID != "set" && (d.Start.Equal(usageAt(3)) || d.End.Equal(usageAt(3))) {
			t.Fatalf("storage changed child attachment: %+v", d)
		}
	}
}

func TestCrankMeterRespectsOuterTemplate(t *testing.T) {
	var j journal
	j.add("move", "meter", day(1), "", moves(`{"partId":"meter","parentId":"arm","slot":"device"}`))
	j.add("move", "arm", day(2), "", moves(`{"partId":"arm","parentId":"set","slot":"local","bikePosition":"crank_arm_left","positionReason":"mount"}`))
	r := sharedCatalog()
	before := replayBikeClaims(t, j)
	after := replayBikeClaims(t, j)
	for id, key := range map[string]string{"arm": "bike.crank_arm", "meter": "bike.power_meter", "set": "bike.crank_arms"} {
		target := Target{PartTarget, id}
		after.Definitions[target] = baseDefinition(r, target, key, "")
	}
	set := Target{PartTarget, "set"}
	def := after.Definitions[set]
	def.Template = &catalog.WorkshopTemplate{Key: "personal.layout", Slots: []catalog.WorkshopSlot{{Key: "local", Omits: []string{"device"}}}}
	after.Definitions[set] = def
	if got := after.NewBikeOmissions(r, before); len(got) != 1 || got[0].Mount.PartID != "meter" || !got[0].Start.Equal(day(2)) {
		t.Fatalf("meter exclusion: %+v", got)
	}
	if got := after.NewBikeOmissions(r, Projection{}); len(got) != 1 || got[0].Mount.PartID != "meter" {
		t.Fatalf("restore ignored exclusion: %+v", got)
	}
	if got := after.NewBikeOmissions(r, after); len(got) > 0 {
		t.Fatal(got)
	}
}

func TestCrankMeterRestoreRejectsImplicitDisplacement(t *testing.T) {
	r := sharedCatalog()
	var j journal
	j.add("move", "a", day(1), "", moves(`{"partId":"a","parentId":"carrier","slot":"device"}`))
	j.add("move", "b", day(2), "", moves(`{"partId":"b","parentId":"carrier","slot":"device"}`))
	p := replayBikeClaims(t, j)
	for _, id := range []string{"a", "b"} {
		part := Target{PartTarget, id}
		p.Definitions[part] = baseDefinition(r, part, "bike.power_meter", "")
	}
	parent := Target{PartTarget, "carrier"}
	p.Definitions[parent] = baseDefinition(r, parent, "bike.crank_arm", "")
	if !p.HasDuplicateBikePositions(r) {
		t.Fatal("unconfirmed displacement on arm restored")
	}
	p.Definitions[parent] = baseDefinition(r, parent, "bike.crank_arms", "")
	if p.HasDuplicateBikePositions(r) {
		t.Fatal("old crankset history rejected")
	}
}
