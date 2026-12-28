package workshop

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// Replay the recorded moves, including implicit removals, before supplying
// the two lever definitions that the position checks consult.
func replayBikeClaims(t *testing.T, j journal) Projection {
	t.Helper()
	p, err := Replay(j.ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		part := Target{PartTarget, id}
		p.Definitions[part] = baseDefinition(sharedCatalog(), part, "bike.trigger", "")
	}
	return p
}

func TestBikeClaimsCorrectedStart(t *testing.T) {
	r := sharedCatalog()
	var j journal
	a := moves(`{"partId":"a","gearId":"bike"}`)
	first := j.add("move", "a", day(1), "", a)
	j.add("move", "b", day(10), "", moves(`{"partId":"b","gearId":"bike"}`))
	j.add("move", "a", day(12), "", moves(`{"partId":"a","gearId":"bike","bikePosition":"shift_lever_left","positionReason":"precision"}`))
	before := replayBikeClaims(t, j)
	next := j.add("move", "a", day(2), first, a)
	j.add("move", "a", day(3), next, a)
	after := replayBikeClaims(t, j)
	if got := BikeConflicts(r, before, after); len(got) != 0 {
		t.Fatalf("date correction reopened unchanged overlap: %+v", got)
	}
	j.add("move", "a", day(5), "", moves(`{"partId":"a"}`))
	j.add("move", "a", day(6), "", a)
	if got := BikeConflicts(r, after, replayBikeClaims(t, j)); len(got) == 0 || !got[0].Start.Equal(day(10)) {
		t.Fatalf("new installation inherited earlier overlap: %+v", got)
	}
}

func TestBikeClaimsCarrierReturnsToBike(t *testing.T) {
	for _, carrier := range []string{"bar", "stem"} {
		t.Run(carrier, func(t *testing.T) {
			var j journal
			j.add("move", "a", day(1), "", moves(`{"partId":"a","parentId":"bar"}`))
			j.add("move", "b", day(1), "", moves(`{"partId":"b","gearId":"bike"}`))
			if carrier == "stem" {
				j.add("move", "bar", day(1), "", moves(`{"partId":"bar","parentId":"stem"}`))
			}
			mount := moves(`{"partId":"` + carrier + `","gearId":"bike"}`)
			j.add("move", carrier, day(1), "", mount)
			before := replayBikeClaims(t, j)
			j.add("move", carrier, day(2), "", moves(`{"partId":"`+carrier+`"}`))
			j.add("move", carrier, day(3), "", mount)
			after := replayBikeClaims(t, j)
			got := BikeConflicts(sharedCatalog(), before, after)
			if len(got) != 1 || got[0].Holder.ID != "bike" || !got[0].Start.Equal(day(3)) {
				t.Fatalf("new conflict on return: %+v", got)
			}
			if got := BikeConflicts(sharedCatalog(), after, after); len(got) != 0 {
				t.Fatalf("unchanged return: %+v", got)
			}
		})
	}
}

func TestBikeClaimsExclusiveDisplacement(t *testing.T) {
	r := sharedCatalog()
	a := `{"partId":"a","gearId":"bike","slot":"shift_lever_right","bikePosition":"shift_lever_right","positionReason":"mount"}`
	b := `{"partId":"b","gearId":"bike","slot":"shift_lever_right","bikePosition":"shift_lever_right","positionReason":"mount"}`
	for _, tc := range []struct {
		name, first, second string
		duplicate           bool
	}{
		{"silent", moves(a), moves(b), true},
		{"explicit removal", moves(a), moves(`{"partId":"a","positionReason":"storage"}`, b), false},
		{"legacy", moves(`{"partId":"a","gearId":"bike","slot":"shift_lever_right"}`), moves(`{"partId":"b","gearId":"bike","slot":"shift_lever_right"}`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var j journal
			j.add("move", "a", day(1), "", tc.first)
			j.add("move", "b", day(2), "", tc.second)
			p := replayBikeClaims(t, j)
			if got := p.HasDuplicateBikePositions(r); got != tc.duplicate {
				t.Fatalf("duplicate=%v, displacements=%+v", got, p.Assembly.displaced)
			}
			j.add("move", "b", day(2), "", moves(`{"partId":"b","positionReason":"storage"}`))
			if got := replayBikeClaims(t, j).HasDuplicateBikePositions(r); got != tc.duplicate {
				t.Fatalf("later removal at the same instant changed the displacement: %v", got)
			}
		})
	}
}

func TestBikeClaimsMergeClipsDisplacement(t *testing.T) {
	source, bike := Target{GearTarget, "source"}, Target{GearTarget, "bike"}
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	mount := func(part, gear Target) Effects {
		return Effects{Moves: []Move{{PartID: part.ID, GearID: gear.ID, Slot: BikeRight, BikePosition: BikeRight, PositionReason: "mount"}}}
	}
	history := []Operation{
		mergeTestOp(t, 1, "source", day(1), "create", source, mergeTestIdentity(source, "bike.road")),
		mergeTestOp(t, 2, "bike", day(1), "create", bike, mergeTestIdentity(bike, "bike.road")),
		mergeTestOp(t, 3, "a", day(1), "create", a, mergeTestIdentity(a, "bike.trigger")),
		mergeTestOp(t, 4, "b", day(1), "create", b, mergeTestIdentity(b, "bike.trigger")),
		mergeTestOp(t, 5, "first", day(1), "move", a, mount(a, source)),
		mergeTestOp(t, 6, "second", day(2), "move", b, mount(b, bike)),
		mergeTestOp(t, 7, "remove", day(3), "move", a, Effects{Moves: []Move{{PartID: a.ID, PositionReason: "storage"}}}),
	}
	before, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	merge := mergeTestOp(t, 8, "merge", day(4), "merge", source, Effects{Merge: &Merge{PrimaryID: bike.ID}})
	after, err := Replay(append(history, merge))
	if err != nil {
		t.Fatal(err)
	}
	got := after.NewBikeDisplacements(sharedCatalog(), before)
	if len(got) != 1 || got[0].Window != (Window{day(2), day(3)}) {
		t.Fatalf("displaced interval: %+v", got)
	}
}

func TestBikeClaimsRepeatedOmissions(t *testing.T) {
	var j journal
	j.add("move", "a", day(1), "", moves(`{"partId":"a","parentId":"bar","slot":"custom"}`))
	j.add("move", "bar", day(1), "", moves(`{"partId":"bar","gearId":"bike","slot":"bars"}`))
	bike := Target{GearTarget, "bike"}
	version := func(n int, omitted ...string) identityVersion {
		template := &catalog.WorkshopTemplate{Slots: []catalog.WorkshopSlot{{Key: "bars", Omits: omitted}}}
		return identityVersion{at: day(n), identity: &Identity{Definition: AssemblyDefinition{Target: bike, Template: template}}}
	}
	before := replayBikeClaims(t, j)
	before.versions[bike] = []identityVersion{version(1, "custom"), version(2)}
	after := replayBikeClaims(t, j)
	after.versions[bike] = []identityVersion{version(1, "custom"), version(2), version(3, "custom"), version(4)}
	got := after.NewBikeOmissions(sharedCatalog(), before)
	if len(got) != 1 || got[0].Window != (Window{day(3), day(4)}) {
		t.Fatalf("new exclusion after gap: %+v", got)
	}
	if got := after.NewBikeOmissions(sharedCatalog(), after); len(got) != 0 {
		t.Fatalf("unchanged exclusions: %+v", got)
	}
	after.versions[bike] = []identityVersion{version(1, "custom"), version(4)}
	got = after.NewBikeOmissions(sharedCatalog(), before)
	if len(got) != 1 || got[0].Window != (Window{day(2), day(4)}) {
		t.Fatalf("extension of old exclusion: %+v", got)
	}

	before.versions[bike] = []identityVersion{version(1, "custom")}
	j.add("move", "bar", day(2), "", moves(`{"partId":"bar"}`))
	j.add("move", "bar", day(3), "", moves(`{"partId":"bar","gearId":"bike","slot":"bars"}`))
	after = replayBikeClaims(t, j)
	after.versions[bike] = before.versions[bike]
	got = after.NewBikeOmissions(sharedCatalog(), before)
	if len(got) != 1 || !got[0].Start.Equal(day(3)) || !got[0].End.IsZero() {
		t.Fatalf("reinstallation under the same exclusion: %+v", got)
	}
}
