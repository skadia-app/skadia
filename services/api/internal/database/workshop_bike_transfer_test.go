package database

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestBikeTransferRequestBoundaries(t *testing.T) {
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	march, april := start.AddDate(0, 2, 0), start.AddDate(0, 3, 0)
	account := gear.NewAccountCatalog(gear.Schema)
	var history []workshop.Operation
	add := func(id string, at time.Time, kind string, target workshop.Target, effect workshop.Effects) {
		t.Helper()
		data, err := json.Marshal(effect)
		if err != nil {
			t.Fatal(err)
		}
		history = append(history, workshop.Operation{ID: id, RequestID: id, Sequence: int64(len(history) + 1),
			At: at, Kind: kind, Version: 1, Source: "manual", Target: target, Data: data})
	}
	create := func(target workshop.Target, key string) {
		t.Helper()
		identity, err := workshop.ResolveIdentity(account, target, workshop.IdentityInput{Name: target.ID, TypeKey: key, Condition: "used"})
		if err != nil {
			t.Fatal(err)
		}
		add(target.ID, start, "create", target, workshop.Effects{Identity: &identity})
	}
	create(workshopGear("bike"), "bike.road")
	for _, id := range []string{"a", "b", "c"} {
		create(workshopPart(id), "bike.handlebar")
	}
	create(workshopPart("lever"), "bike.trigger")
	create(workshopGear("other"), "bike.road")
	create(workshopPart("secondLever"), "bike.trigger")
	move := func(id string, at time.Time, moves ...workshop.Move) {
		add(id, at, "move", workshopPart(moves[0].PartID), workshop.Effects{Moves: moves})
	}
	bar := func(id string) workshop.Move {
		return workshop.Move{PartID: id, GearID: "bike", Slot: "handlebar"}
	}
	move("initial", start, bar("a"), workshop.Move{PartID: "lever", ParentID: "a", Slot: workshop.BikeLeft, BikePosition: workshop.BikeLeft, PositionReason: "mount"})
	preview := func(t *testing.T, count int, answers map[string]string) bikePlan {
		t.Helper()
		journal := slices.Clone(history)
		first := len(journal) - count
		before, err := workshop.PreviewAttachments(journal[:first])
		if err != nil {
			t.Fatal(err)
		}
		for i := first; i < len(journal); i++ {
			journal[i].RequestID = "request"
		}
		b := bikePlan{registry: account.WorkshopCatalog(), before: before, ops: slices.Clone(journal[first:]), asked: map[string]bool{}, answers: maps.Clone(answers)}
		if err := b.prepare(&WorkshopRequest{Changes: make([]WorkshopChange, count)}, journal); err != nil {
			t.Fatal(err)
		}
		if b.invalid || len(b.answers) != 0 {
			t.Fatalf("rejected decisions: %v", b.answers)
		}
		return b
	}
	expect := func(t *testing.T, plan bikePlan, at time.Time, old, next string) string {
		t.Helper()
		if len(plan.issues) != 1 {
			t.Fatalf("expected one transfer from %s to %s, got %+v", old, next, plan.issues)
		}
		q := plan.issues[0]
		if q.Code != "bikeHandlebar" || q.Target.ID != "lever" || q.Parameters["start"] != at || q.Parameters["parentId"] != old ||
			q.Parameters["nextParentId"] != next || !slices.Contains(q.Choices, "transfer") {
			t.Fatalf("unexpected transfer: %+v", q)
		}
		return q.Key
	}
	base := len(history)
	t.Run("reverse chronological request", func(t *testing.T) {
		move("second", april, workshop.Move{PartID: "b"}, bar("c"))
		move("first", march, workshop.Move{PartID: "a"}, bar("b"))
		first := expect(t, preview(t, 2, nil), march, "a", "b")
		answers := map[string]string{first: "transfer"}
		second := expect(t, preview(t, 2, answers), april, "b", "c")
		answers[second] = "transfer"
		plan := preview(t, 2, answers)
		if len(plan.issues) != 0 || plan.after.Lifecycle.At(workshopPart("lever"), march).ParentID != "b" || plan.after.Lifecycle.At(workshopPart("lever"), april).ParentID != "c" {
			t.Fatalf("incorrect transfers: %+v, %+v", plan.issues, plan.after.Timeline.Direct)
		}
	})
	t.Run("same instant", func(t *testing.T) {
		history = history[:base]
		move("remove", march, workshop.Move{PartID: "a"})
		move("install", march, bar("b"))
		expect(t, preview(t, 2, nil), march, "a", "b")
		if plan := preview(t, 1, nil); len(plan.issues) != 0 {
			t.Fatalf("reopened a recorded removal: %+v", plan.issues)
		}
		move("repeat", march, workshop.Move{PartID: "a"})
		if plan := preview(t, 2, nil); len(plan.issues) != 0 {
			t.Fatalf("redundant detach reopened a recorded removal: %+v", plan.issues)
		}
	})
	t.Run("reciprocal transfers in separate moves", func(t *testing.T) {
		history = history[:base]
		move("otherInitial", start, workshop.Move{PartID: "b", GearID: "other", Slot: "handlebar"},
			workshop.Move{PartID: "secondLever", ParentID: "b", Slot: workshop.BikeLeft, BikePosition: workshop.BikeLeft, PositionReason: "mount"})
		move("remove", march, workshop.Move{PartID: "a"}, workshop.Move{PartID: "b"})
		move("installB", march, bar("b"))
		move("installA", march, workshop.Move{PartID: "a", GearID: "other", Slot: "handlebar"})
		plan := preview(t, 3, nil)
		if len(plan.issues) != 2 {
			t.Fatalf("expected both transfer decisions: %+v", plan.issues)
		}
		plan = preview(t, 3, map[string]string{plan.issues[0].Key: "transfer", plan.issues[1].Key: "transfer"})
		if len(plan.issues) != 0 || len(plan.effects[2].Moves) != 3 ||
			plan.after.Lifecycle.At(workshopPart("lever"), march).ParentID != "b" ||
			plan.after.Lifecycle.At(workshopPart("secondLever"), march).ParentID != "a" {
			t.Fatalf("reciprocal transfers split: %+v, %+v", plan.issues, plan.effects)
		}
	})
}

func TestWorkshopBikeNestedTransfer(t *testing.T) {
	x := newWorkshopSwapTest(t)
	x.commit(WorkshopChange{Kind: "catalog", At: x.start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"catalog":{"templates":[
		{"key":"personal.stem","labels":{"en":"Stem"},"componentType":"bike.stem","slots":[{"key":"bar","componentType":"bike.handlebar"}]},
		{"key":"personal.old","labels":{"en":"Original"},"componentType":"bike.handlebar","slots":[{"key":"a","componentType":"bike.trigger"},{"key":"bell","componentType":"bike.bell"}]},
		{"key":"personal.next","labels":{"en":"Spare"},"componentType":"bike.handlebar","slots":[{"key":"a","componentType":"bike.trigger"},{"key":"b","labels":{"en":"Spare clamp"},"componentType":"bike.trigger"},{"key":"ring","componentType":"bike.bell"}]}
	]}}`)})
	part := func(id, key string) string {
		t.Helper()
		return x.commit(x.create("part", id, `{"typeKey":"bike.`+key+`","name":"`+id+`","templateKey":"personal.`+id+`"}`)).References[id].ID
	}
	stem, old, next := part("stem", "stem"), part("old", "handlebar"), part("next", "handlebar")
	left, right, bell := x.part("bike.trigger", "Left"), x.part("bike.trigger", "Right"), x.part("bike.bell", "Bell")
	x.commit(workshopMoves(x.day(2), stem,
		workshop.Move{PartID: stem, GearID: x.bike},
		workshop.Move{PartID: old, ParentID: stem, Slot: "bar"},
		workshop.Move{PartID: left, ParentID: old, Slot: "a", BikePosition: workshop.BikeLeft},
		workshop.Move{PartID: right, ParentID: next, Slot: "a", BikePosition: workshop.BikeRight},
		workshop.Move{PartID: bell, ParentID: old, Slot: "bell"}))
	r := x.request(workshopMoves(x.day(12), old, workshop.Move{PartID: old}, workshop.Move{PartID: next, ParentID: stem, Slot: "bar"}))
	p := x.preview(r)
	if len(p.blocking()) != 2 {
		t.Fatalf("expected two choices: %+v", p.Issues)
	}
	for _, issue := range p.blocking() {
		if issue.Parameters["gearId"] != x.bike || slices.Contains(issue.Choices, "transfer:a") {
			t.Fatalf("wrong bike or occupied position: %+v", issue)
		}
	}
	x.bikeAnswer(&r, "bikeHandlebar", left, "transfer:b")
	x.bikeAnswer(&r, "bikeHandlebar", bell, "transfer:ring")
	x.saveBike(r)
	if at := x.bikeRow(left).At; at.ParentID != next || at.Slot != "b" || !at.Since.Equal(x.day(2)) || at.BikePosition != workshop.BikeLeft {
		t.Fatalf("wrong transfer %+v", at)
	}
	if at := x.bikeRow(right).At; at.ParentID != next || at.Slot != "a" || !at.DirectSince.Equal(x.day(2)) {
		t.Fatalf("displaced occupant %+v", at)
	}
	if at := x.bikeRow(bell).At; at.ParentID != next || at.Slot != "ring" {
		t.Fatalf("missing renamed position %+v", at)
	}
}

// Swapping entire stems changes the effective handlebars without moving
// either of them directly. The incoming stem hides one of the local slots.
func TestBikeTransferDestinations(t *testing.T) {
	start, at := time.Unix(1, 0).UTC(), time.Unix(2, 0).UTC()
	b := bikePlan{registry: gear.Schema.WorkshopCatalog(), asked: map[string]bool{}, answers: map[string]string{}}
	b.after.Definitions = map[workshop.Target]workshop.AssemblyDefinition{}
	define := func(id, key string, slots ...catalog.WorkshopSlot) {
		target := workshopPart(id)
		d := workshop.AssemblyDefinition{Target: target, TypeKey: key}
		if len(slots) != 0 {
			d.Template = &catalog.WorkshopTemplate{Key: "personal." + id, ComponentType: key, Slots: slots}
		}
		b.after.Definitions[target] = d
	}
	define("stem", "bike.stem", catalog.WorkshopSlot{Key: "bar", ComponentType: "bike.handlebar", Omits: []string{"hidden"}})
	define("old", "bike.handlebar")
	define("next", "bike.handlebar",
		catalog.WorkshopSlot{Key: "hidden", ComponentType: "bike.trigger"},
		catalog.WorkshopSlot{Key: "clamp", ComponentType: "bike.trigger"},
		catalog.WorkshopSlot{Key: "shared", ComponentType: "bike.trigger", Multiple: true})
	define("left", "bike.trigger")
	define("right", "bike.trigger")
	moves := []workshop.Move{{PartID: "previous"}, {PartID: "stem", GearID: "bike"}}
	b.ops = []workshop.Operation{{ID: "swap", At: at, Order: 1}, {ID: "unrelated", At: at, Order: 2}}
	b.after.Operations = b.ops
	unrelated := workshop.Effects{Moves: []workshop.Move{{PartID: "unrelated"}}}
	b.effects = []workshop.Effects{{Moves: moves}, unrelated}
	var err error
	b.after.Timeline, err = workshop.BuildTimeline([]workshop.Change{
		{ID: "first", At: start, Moves: []workshop.Move{
			{PartID: "previous", GearID: "bike"}, {PartID: "old", ParentID: "previous", Slot: "bar"}, {PartID: "next", ParentID: "stem", Slot: "bar"},
			{PartID: "left", ParentID: "old", Slot: workshop.BikeLeft, BikePosition: workshop.BikeLeft},
			{PartID: "right", ParentID: "old", Slot: workshop.BikeRight, BikePosition: workshop.BikeRight},
		}},
		{ID: "swap", At: at, Order: 1, Moves: moves},
	})
	if err != nil {
		t.Fatal(err)
	}
	b.after.Lifecycle, err = workshop.BuildLifecycle(b.after.Timeline, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.swaps(nil); err != nil {
		t.Fatal(err)
	}
	if len(b.issues) != 2 || !slices.Equal(b.issues[0].Choices, []string{"stay", "transfer:clamp", "transfer:shared", "store"}) {
		t.Fatalf("unexpected destinations: %+v", b.issues)
	}
	for _, choice := range []string{"transfer:clamp", "transfer:shared"} {
		plan := b
		plan.issues = nil
		plan.asked = map[string]bool{}
		plan.effects = []workshop.Effects{{Moves: slices.Clone(moves)}, unrelated}
		plan.answers = map[string]string{b.issues[1].Key: choice}
		if err := plan.swaps(nil); err != nil {
			t.Fatal(err)
		}
		if len(plan.effects[0].Moves) != len(moves)+1 || len(plan.effects[1].Moves) != 1 {
			t.Fatalf("transfer on unrelated operation: %+v", plan.effects)
		}
		if len(plan.issues) != 1 || slices.Contains(plan.issues[0].Choices, "transfer:clamp") != (choice == "transfer:shared") || !slices.Contains(plan.issues[0].Choices, "transfer:shared") {
			t.Fatalf("reservation %s: %+v", choice, plan.issues)
		}
	}
}

func TestWorkshopBikeTransferOccupiedSide(t *testing.T) {
	x := newWorkshopSwapTest(t)
	old, next := x.part("bike.handlebar", "Old"), x.part("bike.handlebar", "Spare")
	first, second := x.part("bike.trigger", "First"), x.part("bike.trigger", "Second")
	x.commit(workshopMoves(x.day(2), old,
		workshop.Move{PartID: old, GearID: x.bike, Slot: "handlebar"},
		workshop.Move{PartID: first, ParentID: old, Slot: workshop.BikeRight},
		workshop.Move{PartID: second, ParentID: next, Slot: workshop.BikeRight}))
	r := x.request(workshopMoves(x.day(12), old, workshop.Move{PartID: old}, workshop.Move{PartID: next, GearID: x.bike, Slot: "handlebar"}))
	x.bikeAnswer(&r, "bikeHandlebar", first, "transfer")
	x.bikeAnswer(&r, "bikeConflict", second, "store")
	x.saveBike(r)
	if at := x.bikeRow(first).At; at.ParentID != next || !at.Since.Equal(x.day(2)) {
		t.Fatalf("wrong transfer %+v", at)
	}
	if at := x.bikeRow(second).At; at.ParentID != "" || at.GearID != "" {
		t.Fatalf("incoming lever still mounted %+v", at)
	}
}
