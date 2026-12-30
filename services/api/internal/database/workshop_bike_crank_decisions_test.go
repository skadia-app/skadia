package database

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestCrankMeterEquippedSlotLabelOutsideChoices(t *testing.T) {
	start, at := time.Unix(1, 0).UTC(), time.Unix(2, 0).UTC()
	const occupiedSlot = "personal.11111111-1111-4111-8111-111111111111"
	b := bikePlan{registry: gear.Schema.WorkshopCatalog()}
	defaults, ok := b.registry.Part("bike.power_meter")
	if !ok {
		t.Fatal("power meter type missing")
	}
	b.after.Definitions = map[workshop.Target]workshop.AssemblyDefinition{
		workshopPart("old"): {Target: workshopPart("old"), TypeKey: "bike.crank_arm"},
		workshopPart("next"): {Target: workshopPart("next"), TypeKey: "bike.crank_arm", Template: &catalog.WorkshopTemplate{
			Key: "personal.arm", ComponentType: "bike.crank_arm", Slots: []catalog.WorkshopSlot{
				{Key: "free", ComponentType: "bike.power_meter", Labels: catalog.Labels{"en": "Spare mount"}},
				{Key: occupiedSlot, ComponentType: "personal.meter", Labels: catalog.Labels{"en": "Existing mount", "de": "Vorhandener Messplatz"}},
			},
		}},
		workshopPart("meter"): {Target: workshopPart("meter"), TypeKey: "bike.power_meter"},
		workshopPart("equipped"): {Target: workshopPart("equipped"), TypeKey: "personal.meter",
			TypePath: []string{"bike.power_meter"}, Defaults: &defaults},
	}
	var err error
	b.after.Timeline, err = workshop.BuildTimeline([]workshop.Change{{ID: "mount", At: start, Moves: []workshop.Move{
		{PartID: "meter", ParentID: "old"}, {PartID: "equipped", ParentID: "next", Slot: occupiedSlot},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	parent := b.after.Definitions[workshopPart("next")]
	for _, issue := range workshop.CheckCompatibility(b.registry, parent, b.after.Definitions[workshopPart("equipped")], occupiedSlot) {
		if issue.Blocking {
			t.Fatalf("existing mounting is not valid: %+v", issue)
		}
	}
	questions := b.crankChildren(at, []bikeStep{{order: 1}}, "old", "next", workshop.BikeArmLeft)
	if len(questions) != 1 {
		t.Fatalf("expected one meter decision: %+v", questions)
	}
	q := questions[0]
	if !slices.Equal(q.issue.Choices, []string{"stay", "transfer:free", "store"}) || len(q.moves) != 1 {
		t.Fatalf("display labels changed the offered moves: %+v", q)
	}
	places, ok := q.issue.Parameters["equippedPositions"].(map[string]string)
	if !ok || places["equipped"] != occupiedSlot {
		t.Fatalf("lost equipped position: %+v", q.issue.Parameters)
	}
	labels, ok := q.issue.Parameters["transferSlots"].(map[string]catalog.Labels)
	if !ok || labels[occupiedSlot]["de"] != "Vorhandener Messplatz" {
		t.Fatalf("lost the name of a nonoffered occupied slot: %+v", labels)
	}
}

func TestStoredLegacyCrankExchangeChoices(t *testing.T) {
	start, at := time.Unix(1, 0).UTC(), time.Unix(2, 0).UTC()
	for _, answer := range []string{"stay", "transfer", "store"} {
		t.Run(answer, func(t *testing.T) {
			b := bikePlan{registry: gear.Schema.WorkshopCatalog(), asked: map[string]bool{}}
			b.after.Definitions = map[workshop.Target]workshop.AssemblyDefinition{}
			for id, key := range map[string]string{"frame": "bike.frame", "old": "bike.crank_arms", "next": "bike.crank_arms", "left": "bike.crank_arm"} {
				b.after.Definitions[workshopPart(id)] = workshop.AssemblyDefinition{Target: workshopPart(id), TypeKey: key}
			}
			initial := workshop.Change{ID: "initial", At: start, Moves: []workshop.Move{
				{PartID: "old", ParentID: "frame", Slot: "legacy-mount"},
				{PartID: "left", ParentID: "old", Slot: workshop.BikeArmLeft, BikePosition: workshop.BikeArmLeft, PositionReason: "mount"},
			}}
			moves := []workshop.Move{{PartID: "old"}, {PartID: "next", ParentID: "frame", Slot: workshop.BikeCrank, BikePosition: workshop.BikeCrank, PositionReason: "mount"}}
			swap := workshop.Change{ID: "swap", At: at, Order: 1, Moves: moves}
			b.ops = []workshop.Operation{{ID: "swap", At: at, Order: 1}}
			b.effects = []workshop.Effects{{Moves: slices.Clone(moves)}}
			var err error
			b.after.Timeline, err = workshop.BuildTimeline([]workshop.Change{initial, swap})
			if err != nil {
				t.Fatal(err)
			}
			if len(b.after.Timeline.Effective) != 0 {
				t.Fatal("stored frame unexpectedly connected to a bicycle")
			}
			b.after.Lifecycle, err = workshop.BuildLifecycle(b.after.Timeline, nil)
			if err != nil {
				t.Fatal(err)
			}
			steps := []bikeStep{{index: 0, order: 1}}
			b.cranksetsAt(at, steps)
			if len(b.issues) != 1 {
				t.Fatalf("expected one arm decision: %+v", b.issues)
			}
			q := b.issues[0]
			if q.Code != "bikeCrankArm" || q.Target.ID != "left" || q.Parameters["nextParentId"] != "next" ||
				!slices.Equal(q.Choices, []string{"stay", "transfer", "store"}) {
				t.Fatalf("unexpected arm decision: %+v", q)
			}
			b.asked, b.issues = map[string]bool{}, nil
			b.answers = map[string]string{q.Key: answer}
			b.cranksetsAt(at, steps)
			if b.invalid || len(b.issues) != 0 || len(b.answers) != 0 {
				t.Fatalf("decision was not accepted: %+v", b.issues)
			}
			swap.Moves = b.effects[0].Moves
			timeline, err := workshop.BuildTimeline([]workshop.Change{initial, swap})
			if err != nil {
				t.Fatal(err)
			}
			lifecycle, err := workshop.BuildLifecycle(timeline, nil)
			if err != nil {
				t.Fatal(err)
			}
			parent := map[string]string{"stay": "old", "transfer": "next", "store": ""}[answer]
			if got := lifecycle.At(workshopPart("left"), at); got.ParentID != parent || got.GearID != "" {
				t.Fatalf("wrong arm disposition: %+v", got)
			}
		})
	}
}
