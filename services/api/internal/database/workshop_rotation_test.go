package database

import (
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopRotationLegacyReadUsesEffectiveMountAndOwnUsage(t *testing.T) {
	const gearID = "bike"
	partA, partB := workshopPart("a"), workshopPart("b")
	equipment := workshopGear(gearID)
	takeover := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := takeover.Add(time.Hour)
	mounts := []workshop.Change{{
		ID: "baseline", At: takeover, Moves: []workshop.Move{{PartID: partB.ID, GearID: gearID, Slot: "chain", Exclusive: true}},
	}}
	timeline, err := workshop.BuildTimeline(mounts)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := workshop.BuildLifecycle(timeline, []workshop.StatusChange{
		{Target: equipment, At: takeover, State: workshop.StatusActive},
		{Target: partA, At: takeover, State: workshop.StatusStored},
		{Target: partB, At: takeover, State: workshop.StatusStored},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := workshop.Projection{Timeline: timeline, Lifecycle: lifecycle,
		Legacy: &workshop.Takeover{At: takeover, Baseline: mounts, Evidence: workshop.LegacyEvidence{
			Items: []workshop.LegacyItem{{Target: partA}, {Target: partB}},
			Members: []workshop.LegacyMember{
				{ID: "old-a", GroupID: "rotation", PartID: partA.ID, Active: new(true)},
				{ID: "old-b", GroupID: "rotation", PartID: partB.ID, Active: new(false), Values: map[workshop.Metric]*float64{workshop.DistanceM: new(999999.)}},
			},
		}},
		Openings: map[workshop.Target]map[workshop.Metric]workshop.Opening{
			partB: {workshop.DistanceM: {Target: partB, Value: 500000, At: takeover, Source: "gear_components", Estimated: true}},
		},
	}
	s := workshopSnapshot{
		owner: "owner", projection: p,
		byTarget: map[workshop.Target]WorkshopItem{
			partA: {Target: partA, Number: 1, Name: "A"},
			partB: {Target: partB, Number: 2, Name: "B"},
		},
		assignments: []workshop.Assignment{{
			ActivityID: "ride", GearID: gearID, StartedAt: now, DistanceM: new(60000.),
		}},
	}
	registry := gear.Schema.WorkshopCatalog()
	template := registry.Templates["bike"]
	definitions := map[workshop.Target]workshop.AssemblyDefinition{
		equipment: {Target: equipment, TypeKey: "bike", Template: &template,
			Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}, Numbers: map[string]float64{"bike.speeds": 12}},
		partA: {Target: partA, TypeKey: "bike.chain", Numbers: map[string]float64{"bike.speeds": 12}},
		partB: {Target: partB, TypeKey: "bike.chain", Numbers: map[string]float64{"bike.speeds": 12}},
	}
	u, err := s.usage(p)
	if err != nil {
		t.Fatal(err)
	}
	g := workshop.RotationGroup{
		ID: "rotation", Name: "Road", GearID: gearID, Position: "chain", Legacy: true,
		MemberIDs: []string{partA.ID, partB.ID}, Order: []string{partA.ID, partB.ID},
		Interval: &workshop.RotationInterval{Metric: workshop.DistanceM, Limit: 500000},
	}
	views, err := s.rotationViews(p, u, []workshop.RotationGroup{g}, registry, definitions, nil, now)
	if err != nil || len(views) != 1 || views[0].ActivePartID != partB.ID {
		t.Fatalf("rotation views = %+v, %v", views, err)
	}
	b := views[0].Rows[0]
	if !b.StartUnknown || b.Progress.Complete || !b.Progress.Unclear ||
		b.Progress.Minimum != 60000 || b.Lifetime[workshop.DistanceM].Value != 560000 {
		t.Fatalf("mounted member = %+v", b)
	}
	legacy, err := s.legacyRotation(gearID, views)
	if err != nil || legacy == nil || legacy.Members[0].IsActive || !legacy.Members[1].IsActive ||
		legacy.Members[1].ID != "old-b" || legacy.Members[1].TotalDistanceM != 560000 ||
		*legacy.SwapIntervalKM != 500 || *legacy.SwapIntervalValue != 500000 {
		t.Fatalf("legacy read = %+v, %v", legacy, err)
	}
	second := workshop.RotationView{ID: "second", GearID: gearID, Position: "other_drive"}
	if _, err := s.legacyRotation(gearID, append(views, second)); !errors.Is(err, ErrWorkshopRotationPreview) {
		t.Fatalf("legacy read for ambiguous drive = %v", err)
	}
}
