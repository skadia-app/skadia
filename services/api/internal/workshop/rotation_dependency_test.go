package workshop

import (
	"errors"
	"testing"
)

// A backdated change that removes a member from its old group makes the
// approval of a later recorded transfer stale. The error names that
// later operation, also when only the backdated change is proposed.
func TestRotationStaleApprovalNamesLaterOperation(t *testing.T) {
	in, _ := rotationFixture("a")
	baseline := &RotationBaseline{At: rotationAt(1), Groups: []RotationGroup{{ID: "source", GearID: "other", Position: "chain", MemberIDs: []string{"a"}, Legacy: true}}}
	transfer := rotationOperation(t, "destination", 1, 3, RotationChange{Kind: CreateRotation, Group: RotationGroup{Position: "chain", MemberIDs: []string{"a"}},
		Approvals: []RotationApproval{{PartID: "a", FromGroupID: "source", FromLegacy: true}}})
	if _, err := rotationGroups(t, []Operation{transfer}, baseline); err != nil {
		t.Fatal(err)
	}
	backdated := rotationOperation(t, "backdated", 2, 2, RotationChange{Kind: SetRotation, Group: RotationGroup{ID: "source", Position: "chain", Legacy: true}})
	backdated.Target = Target{GearTarget, "other"}
	history := []Operation{transfer, backdated}
	_, err := rotationGroups(t, history, baseline)
	if dep, ok := errors.AsType[*DependentOperationError](err); !ok || dep.OperationID != transfer.ID {
		t.Fatalf("replay: %v", err)
	}
	_, _, err = rotationPreviews(t, history, baseline, in, backdated.ID)
	if dep, ok := errors.AsType[*DependentOperationError](err); !ok || dep.OperationID != transfer.ID {
		t.Fatalf("preview: %v", err)
	}
}
