package workshop

import (
	"testing"
)

func TestRotationDismissalNamesOnlyItsPoint(t *testing.T) {
	op := Operation{ID: "op", Kind: "rotation", Target: Target{GearTarget, "bike"}}
	point := RotationPoint{LegacyReference{legacyRotationMember, "m"}, "rotation_order_unresolved"}
	if err := (&RotationChange{Kind: DismissRotation, Point: &point}).Validate(op); err != nil {
		t.Error(err)
	}
	cost := point
	cost.Code = "cost_date"
	for name, c := range map[string]RotationChange{
		"without a point":       {Kind: DismissRotation},
		"with settings":         {Kind: DismissRotation, Point: &point, Group: RotationGroup{Position: "chain"}},
		"about something else":  {Kind: DismissRotation, Point: &cost},
		"settings with a point": {Kind: DissolveRotation, Point: &point, Group: RotationGroup{ID: "g"}},
	} {
		if (&c).Validate(op) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	change := RotationChange{Kind: DismissRotation, Point: &point}
	if err := change.Remap(func(kind, id string) (string, error) { return kind + "/" + id, nil }); err != nil || point.ID != "chain_rotation_members/m" {
		t.Errorf("remapped %+v: %v", point, err)
	}
}
