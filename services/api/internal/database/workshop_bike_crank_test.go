package database

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopCrankMeterChoices(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	left, right, next := x.part("bike.crank_arm", "Left"), x.part("bike.crank_arm", "Right"), x.part("bike.crank_arm", "Spare")
	stay, take, star := x.part("bike.power_meter", "First"), x.part("bike.power_meter", "Second"), x.part("bike.power_meter", "Spider")
	x.commit(workshopMoves(x.day(2), set,
		workshop.Move{PartID: set, GearID: x.bike, Slot: workshop.BikeCrank},
		workshop.Move{PartID: left, ParentID: set, Slot: workshop.BikeArmLeft},
		workshop.Move{PartID: right, ParentID: set, Slot: workshop.BikeArmRight},
		workshop.Move{PartID: stay, ParentID: left}, workshop.Move{PartID: take, ParentID: left}, workshop.Move{PartID: star, ParentID: set}))
	r := x.request(workshopMoves(x.day(12), left, workshop.Move{PartID: left}),
		workshopMoves(x.day(12), next, workshop.Move{PartID: next, ParentID: set, Slot: workshop.BikeArmLeft}))
	x.bikeAnswer(&r, "bikeCrankMeter", stay, "stay")
	x.bikeAnswer(&r, "bikeCrankMeter", take, "transfer")
	x.saveBike(r)
	for _, id := range []string{set, right, star} {
		if a := x.bikeRow(id).At; a.GearID != x.bike || !a.Since.Equal(x.day(2)) || !a.DirectSince.Equal(x.day(2)) {
			t.Fatalf("unrelated change %+v", a)
		}
	}
	if a := x.bikeRow(stay).At; a.GearID != "" || a.ParentID != left || !a.DirectSince.Equal(x.day(2)) {
		t.Fatalf("retained %+v", a)
	}
	if a := x.bikeRow(take).At; a.ParentID != next || a.Position != workshop.BikeArmLeft || !a.Since.Equal(x.day(2)) || !a.DirectSince.Equal(x.day(12)) {
		t.Fatalf("transferred %+v", a)
	}
}

func TestWorkshopCrankEquippedSet(t *testing.T) {
	x := newWorkshopSwapTest(t)
	old, next := x.part("bike.crank_arms", "Set"), x.part("bike.crank_arms", "Spare")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	first, second := x.part("bike.power_meter", "First"), x.part("bike.power_meter", "Second")
	x.commit(workshopMoves(x.day(2), old, workshop.Move{PartID: old, GearID: x.bike, Slot: workshop.BikeCrank},
		workshop.Move{PartID: a, ParentID: old, Slot: workshop.BikeArmLeft}, workshop.Move{PartID: b, ParentID: next, Slot: workshop.BikeArmLeft},
		workshop.Move{PartID: first, ParentID: a}, workshop.Move{PartID: second, ParentID: b}))
	r := x.request(workshopMoves(x.day(12), next, workshop.Move{PartID: old}, workshop.Move{PartID: next, GearID: x.bike, Slot: workshop.BikeCrank}))
	x.bikeAnswer(&r, "bikeCrankArm", a, "transfer")
	x.bikeAnswer(&r, "bikeConflict", b, "store")
	if q := x.preview(r).blocking(); len(q) != 1 || q[0].Target.ID != second || q[0].Parameters["equipped"] == nil {
		t.Fatalf("meter preview %+v", q)
	}
	x.bikeAnswer(&r, "bikeCrankMeter", second, "transfer")
	x.saveBike(r)
	if m := x.bikeRow(first).At; m.ParentID != a || !m.Since.Equal(x.day(2)) || !m.DirectSince.Equal(x.day(2)) {
		t.Fatalf("carried %+v", m)
	}
	if m := x.bikeRow(second).At; m.ParentID != a || !m.Since.Equal(x.day(12)) {
		t.Fatalf("transferred %+v", m)
	}
}

func TestWorkshopCrankStorageAndRetirement(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	left := x.commit(x.create("part", "arm", `{"name":"Arm","typeKey":"bike.crank_arm","attributes":{"position.left_right":"right","bike.integrated_power_meter":true}}`)).References["arm"].ID
	for _, m := range []workshop.Move{{PartID: left, ParentID: set}, {PartID: left, GearID: x.bike, Slot: workshop.BikeArmLeft}} {
		if p := x.preview(x.request(workshopMoves(x.day(2), left, m))); !slices.Contains(workshopIssueCodes(p.blocking()), "bikePlace") {
			t.Fatalf("invalid arm %+v", p.Issues)
		}
	}
	meter := x.part("bike.power_meter", "Meter")
	r := x.request(workshopMoves(x.day(3), left, workshop.Move{PartID: left, ParentID: set, Slot: workshop.BikeArmLeft}, workshop.Move{PartID: meter, ParentID: left}))
	x.bikeAnswer(&r, "bikeSideMismatch", left, "correct")
	x.saveBike(r)
	if row := x.bikeRow(left); row.Attributes["position.left_right"] != "left" || row.Attributes["bike.integrated_power_meter"] != true {
		t.Fatalf("attributes %+v", row.Attributes)
	}
	if row := x.bikeRow(meter); row.At.Position != workshop.BikeArmLeft || row.At.GearID != "" {
		t.Fatalf("stored %+v", row.At)
	}
	r = x.request(WorkshopChange{Kind: "status", At: x.day(5), Target: workshopPartRef(set), Data: json.RawMessage(`{"state":"retired"}`)})
	x.bikeAnswer(&r, "bikeCrankRetire", left, "stay")
	x.bikeAnswer(&r, "bikeCrankRetire", meter, "stay")
	x.saveBike(r)
	if m := x.bikeRow(meter).At; m.ParentID != left || m.Reminders || m.State == workshop.StatusRetired {
		t.Fatalf("retired with set %+v", m)
	}
}

func TestWorkshopCrankHistoryInStorage(t *testing.T) {
	start, at := workshopViewDay(1, 1), workshopViewDay(3, 1)
	attach := func(part, slot string) workshop.Move {
		return workshop.Move{PartID: part, ParentID: "wheel", Slot: slot, BikePosition: workshop.BikeArmLeft, PositionReason: "mount"}
	}
	s := workshopViewFixture(t, []workshop.Change{
		{At: start, Moves: []workshop.Move{attach("p", "first")}},
		{At: at, Moves: []workshop.Move{{PartID: "p"}}},
		{At: at, Moves: []workshop.Move{attach("r", "second")}},
	}, nil)
	view := workshopViewRead(t, s, WorkshopQuery{Section: "operations", From: "2025-03-01", Through: "2025-03-31"})
	got := view.Exchanges["1"]
	if len(got) != 1 || got[0].ParentID != "wheel" || got[0].Position != workshop.BikeArmLeft || got[0].RemovedPartID != "p" || got[0].MountedPartID != "r" || len(view.Exchanges["2"]) != 0 {
		t.Fatalf("storage exchange: %+v", view.Exchanges)
	}
}

func TestWorkshopCrankMeterChangesSide(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	arm := x.part("bike.crank_arm", "Arm")
	meter := x.part("bike.power_meter", "Meter")
	x.commit(workshopMoves(x.day(2), set,
		workshop.Move{PartID: set, GearID: x.bike, Slot: workshop.BikeCrank},
		workshop.Move{PartID: arm, ParentID: set, Slot: workshop.BikeArmLeft},
		workshop.Move{PartID: meter, ParentID: arm}))
	x.commit(workshopMoves(x.day(8), arm, workshop.Move{PartID: arm, ParentID: set, Slot: workshop.BikeArmRight}))
	if m := x.bikeRow(meter).At; m.Position != workshop.BikeArmRight || !m.Since.Equal(x.day(8)) || !m.DirectSince.Equal(x.day(2)) {
		t.Fatalf("side change %+v", m)
	}
	// A local name matching the previous effective side cannot silently evict the arm.
	move := workshop.Move{PartID: meter, ParentID: set, Slot: workshop.BikeArmRight}
	if p := x.preview(x.request(workshopMoves(x.day(10), meter, move))); !slices.Contains(workshopIssueCodes(p.blocking()), "bikeConflict") {
		t.Fatalf("occupied slot %+v", p.Issues)
	}
	x.commit(workshopMoves(x.day(10), meter, workshop.Move{PartID: arm}, move))
	if m := x.bikeRow(meter).At; m.ParentID != set || !m.Since.Equal(x.day(10)) || !m.DirectSince.Equal(x.day(10)) {
		t.Fatalf("same local name %+v", m)
	}
}

func TestWorkshopCrankMeterImmediateReinstallation(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	arm := x.part("bike.crank_arm", "Arm")
	meter := x.part("bike.power_meter", "Meter")
	on := workshop.Move{PartID: meter, ParentID: arm}
	x.commit(workshopMoves(x.day(1), set, workshop.Move{PartID: set, GearID: x.bike, Slot: workshop.BikeCrank}, workshop.Move{PartID: arm, ParentID: set, Slot: workshop.BikeArmLeft}, on))
	x.saveBike(x.request(workshopMoves(x.day(5), meter, workshop.Move{PartID: meter}), workshopMoves(x.day(5), meter, on)))
	if m := x.bikeRow(meter).At; !m.Since.Equal(x.day(5)) || !m.DirectSince.Equal(x.day(5)) {
		t.Fatalf("storage lost: %+v", m)
	}
	at := x.day(6)
	x.saveBike(x.request(workshopMoves(at, meter, workshop.Move{PartID: meter, ParentID: set}),
		workshopMoves(at, meter, workshop.Move{PartID: meter}), workshopMoves(at, meter, on)))
	if m := x.bikeRow(meter).At; !m.Since.Equal(at) || !m.DirectSince.Equal(at) {
		t.Fatalf("storage after intermediate transfer lost: %+v", m)
	}
	removed := x.commit(workshopMoves(x.day(7), meter, workshop.Move{PartID: meter}))
	change := workshopMoves(x.day(7), meter, workshop.Move{PartID: meter, ParentID: set, CrankStorage: true})
	change.Supersedes = removed.OperationIDs[0]
	x.saveBike(x.request(change))
	if m := x.bikeRow(meter).At; m.ParentID != set || !m.Since.Equal(x.day(7)) {
		t.Fatalf("stale storage: %+v", m)
	}
}

func TestWorkshopCrankPairedSlotLabel(t *testing.T) {
	x := workshopSelection{workshopSnapshot: &workshopSnapshot{}}
	slot := catalog.WorkshopSlot{Key: workshop.BikeArmRight, ComponentType: "bike.power_meter", Labels: catalog.Labels{"en": "Spider"}}
	x.projection.Definitions = map[workshop.Target]workshop.AssemblyDefinition{
		workshopPart("set"):   {TypeKey: "bike.crank_arms", Template: &catalog.WorkshopTemplate{Slots: []catalog.WorkshopSlot{slot}}},
		workshopPart("meter"): {TypeKey: "bike.power_meter"},
	}
	got := x.pairExchanges(workshop.Operation{At: workshopViewDay(3, 1), Order: 1},
		[]workshop.DirectSpan{{PartID: "pedals", ParentID: "set"}},
		[]workshop.DirectSpan{{PartID: "meter", ParentID: "set", Slot: slot.Key}})
	if len(got) != 1 || got[0].SlotLabels["en"] != "Spider" {
		t.Fatalf("lost local slot name: %+v", got)
	}
}
