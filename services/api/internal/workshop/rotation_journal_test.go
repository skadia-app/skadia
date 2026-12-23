package workshop

import (
	"encoding/json"
	"testing"
)

func rotationOperation(t *testing.T, id string, seq int64, hour int, change RotationChange) Operation {
	t.Helper()
	data, err := json.Marshal(struct {
		Rotation RotationChange `json:"rotation"`
	}{change})
	if err != nil {
		t.Fatal(err)
	}
	return Operation{ID: id, Sequence: seq, At: rotationAt(hour), RequestID: id, Kind: "rotation", Version: 1,
		Source: "manual", Target: Target{GearTarget, "bike"}, Data: data}
}

func rotationGroups(t *testing.T, history []Operation, baseline *RotationBaseline) ([]RotationGroup, error) {
	t.Helper()
	j, err := openJournal(history)
	if err != nil {
		t.Fatal(err)
	}
	return replayRotations(j, baseline, nil)
}

func rotationPreviews(t *testing.T, history []Operation, baseline *RotationBaseline, in RotationInput, proposed ...string) ([]RotationGroup, map[string]RotationPreview, error) {
	t.Helper()
	j, err := openJournal(history)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, id := range proposed {
		ids[id] = true
	}
	return previewRotations(j, baseline, ids, func(Operation) RotationBoundary {
		return RotationBoundary{Registry: in.Registry, Definitions: in.Definitions}
	})
}

func TestRotationPreviewPlansSubsequentCommandsAfterApproval(t *testing.T) {
	in, _ := rotationFixture("a", "b")
	op := rotationOperation(t, "destination", 1, 2, RotationChange{Kind: CreateRotation, Group: RotationGroup{Position: "chain", MemberIDs: []string{"a"}}})
	edit := rotationOperation(t, "edit", 2, 2, RotationChange{Kind: SetRotation, Group: RotationGroup{ID: "destination", Position: "chain", MemberIDs: []string{"a", "b"}}})
	baseline := &RotationBaseline{At: rotationAt(1), Groups: []RotationGroup{{ID: "source", GearID: "other", Position: "chain", MemberIDs: []string{"a"}, Legacy: true}}}
	history := []Operation{op, edit}
	if _, err := rotationGroups(t, history, baseline); err == nil {
		t.Fatal("strict replay accepted an unapproved transfer")
	}
	groups, previews, err := rotationPreviews(t, history, baseline, in, op.ID, edit.ID)
	if err != nil || len(groups) != 2 || len(groups[1].MemberIDs) != 2 || len(previews[edit.ID].Approvals) != 0 {
		t.Fatalf("preview = %+v, %+v, %v", groups, previews, err)
	}
	moves := previews[op.ID].Approvals
	if len(moves) != 1 || moves[0] != (RotationApproval{PartID: "a", FromGroupID: "source", FromLegacy: true}) {
		t.Fatalf("approvals = %+v", moves)
	}
}

func TestRotationJournalRemapsOnlyTypedReferences(t *testing.T) {
	rotation := RotationChange{Kind: SetRotation, Group: RotationGroup{
		ID: "same", GearID: "same", Position: "same", Name: "same", Legacy: true,
		MemberIDs: []string{"same"}, Order: []string{"same"},
	}, Approvals: []RotationApproval{{PartID: "same", FromGroupID: "same"}}}
	err := rotation.Remap(func(kind, id string) (string, error) { return kind + ":" + id, nil })
	g := rotation.Group
	if err != nil || g.ID != "chain_rotation_groups:same" || g.GearID != "gear:same" ||
		g.Position != "same" || g.Name != "same" || g.Order[0] != "part:same" || g.MemberIDs[0] != "part:same" ||
		rotation.Approvals[0] != (RotationApproval{PartID: "part:same", FromGroupID: "same"}) {
		t.Fatalf("remapping = %+v, %v", rotation, err)
	}
}

func TestRotationJournalKeepsCreationIdentityThroughCorrection(t *testing.T) {
	first := rotationOperation(t, "group", 1, 1, RotationChange{Kind: CreateRotation, Group: RotationGroup{Position: "chain", MemberIDs: []string{"a"}}})
	correction := rotationOperation(t, "corrected", 3, 1, RotationChange{Kind: CreateRotation, Group: RotationGroup{Position: "chain", MemberIDs: []string{"b"}}})
	correction.Supersedes = first.ID
	edit := rotationOperation(t, "edit", 2, 2, RotationChange{Kind: SetRotation, Group: RotationGroup{ID: "group", Position: "chain", Interval: &RotationInterval{DistanceM, 123}}})
	for _, tc := range []struct {
		hour    int
		part    string
		history []Operation
	}{
		{1, "b", []Operation{first, correction}}, {2, "", []Operation{first, edit, correction}},
	} {
		groups, err := rotationGroups(t, tc.history, nil)
		if err != nil || len(groups) != 1 || groups[0].ID != "group" {
			t.Fatalf("groups at %d: %+v, %v", tc.hour, groups, err)
		}
		if tc.part == "" && len(groups[0].MemberIDs) != 0 || tc.part != "" && (len(groups[0].MemberIDs) != 1 || groups[0].MemberIDs[0] != tc.part) {
			t.Fatalf("members at %d: %+v", tc.hour, groups[0])
		}
	}
}

func TestRotationTransferApprovalIsScopedToSourceGroup(t *testing.T) {
	create := rotationOperation(t, "destination", 1, 2, RotationChange{Kind: CreateRotation, Group: RotationGroup{Position: "chain", MemberIDs: []string{"a"}},
		Approvals: []RotationApproval{{PartID: "a", FromGroupID: "source", FromLegacy: true}}})
	source := RotationGroup{ID: "source", GearID: "other", Position: "chain", MemberIDs: []string{"a"}, Legacy: true}
	baseline := &RotationBaseline{At: rotationAt(1), Groups: []RotationGroup{source}}
	groups, err := rotationGroups(t, []Operation{create}, baseline)
	if err != nil || len(groups) != 2 || len(groups[0].MemberIDs) != 0 || groups[1].MemberIDs[0] != "a" {
		t.Fatalf("confirmed transfer: %+v, %v", groups, err)
	}
	baseline.Groups[0].ID = "unrelated-source"
	if _, err := rotationGroups(t, []Operation{create}, baseline); err == nil {
		t.Fatal("confirmation applied to a different source group")
	}
}
