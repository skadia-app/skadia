package workshop

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func rotationAt(hour int) time.Time {
	return time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
}

func rotationFixture(parts ...string) (RotationInput, []StatusChange) {
	r := gear.Schema.WorkshopCatalog()
	bike := r.Templates["bike"]
	in := RotationInput{
		AsOf: rotationAt(10), Registry: r,
		Groups:      []RotationGroup{{ID: "rotation", GearID: "bike", Position: "chain", MemberIDs: parts, Interval: &RotationInterval{DistanceM, 500000}}},
		Definitions: map[Target]AssemblyDefinition{},
		Parts:       map[string]RotationPartEvidence{},
	}
	var statuses []StatusChange
	for _, id := range []string{"bike", "other"} {
		target := Target{GearTarget, id}
		in.Definitions[target] = AssemblyDefinition{Target: target, TypeKey: "bike", Template: &bike,
			Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}, Numbers: map[string]float64{"bike.speeds": 12}}
		statuses = append(statuses, StatusChange{Target: target, At: rotationAt(0), State: StatusActive})
	}
	for i, id := range parts {
		target := Target{PartTarget, id}
		in.Definitions[target] = AssemblyDefinition{Target: target, TypeKey: "bike.chain", Numbers: map[string]float64{"bike.speeds": 12}}
		in.Parts[id] = RotationPartEvidence{Number: int64(i + 1)}
		statuses = append(statuses, StatusChange{Target: target, At: rotationAt(0), State: StatusNew})
	}
	return in, statuses
}

func TestRotationGroupChangeKeepsMembershipExplicit(t *testing.T) {
	in, _ := rotationFixture("a", "b")
	original := in.Groups[0]
	original.Order = []string{"b", "a"}
	in.Groups[0] = original
	change := RotationChange{Kind: SetRotation, Group: RotationGroup{ID: "other", GearID: "other", Position: "chain", MemberIDs: []string{"a"}}}
	if err := ValidateRotationGroup(in.Registry, in.Definitions, change.Group); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanRotationChange(in.Groups, change)
	if err != nil || !slices.Equal(plan.Transfers, []RotationTransfer{{"a", "rotation", "other"}}) {
		t.Fatalf("plan %+v, error %v", plan, err)
	}
	if !slices.Equal(in.Groups[0].MemberIDs, []string{"a", "b"}) ||
		!slices.Equal(plan.Groups[0].Order, []string{"b"}) || !slices.Equal(plan.Groups[1].MemberIDs, []string{"a"}) {
		t.Fatalf("planned %+v", plan.Groups)
	}
	plan, err = PlanRotationChange(plan.Groups, RotationChange{Kind: DissolveRotation, Group: RotationGroup{ID: "other"}})
	if err != nil || len(plan.Groups) != 1 || plan.Groups[0].ID != "rotation" {
		t.Fatalf("dissolved %+v, error %v", plan, err)
	}
	for _, invalid := range []RotationGroup{
		{ID: "clash", GearID: "bike", Position: "chain"},
		{ID: "rotation", GearID: "other", Position: "chain"},
		{ID: "rotation", GearID: "bike", Position: "chain", Interval: &RotationInterval{Uses, 2}},
		{ID: "rotation", GearID: "bike", Position: "chain", Interval: &RotationInterval{DistanceM, 0}},
		{ID: "rotation", GearID: "bike", Position: "chain", MemberIDs: []string{"a", "b"}, Order: []string{"b"}},
	} {
		if _, err := PlanRotationChange(in.Groups, RotationChange{Kind: SetRotation, Group: invalid}); err == nil {
			t.Errorf("accepted invalid rotation group %+v", invalid)
		}
	}
}
