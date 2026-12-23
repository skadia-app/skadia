package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) bike(t *testing.T, name, typeKey string) string {
	t.Helper()
	g, err := f.db.CreateGear(t.Context(), f.owner, &model.GearCreate{Name: name, Type: typeKey, Scope: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	return g.ID
}

// The older routes preview and confirm the merge the workshop records.
func TestWorkshopCompatMergeGear(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	primary, source := f.bike(t, "Road", "bike.road"), f.bike(t, "Road 2", "bike.road")
	part := f.part(t, source, "Saddle", "bike.saddle")
	reason := func(err error) string {
		t.Helper()
		conflict, ok := errors.AsType[*GearMergeConflict](err)
		if !ok {
			t.Fatalf("want a merge conflict, got %v", err)
		}
		return conflict.Reason
	}

	before := f.operations(t)
	preview, err := db.PreviewGearMerge(ctx, f.owner, primary, source)
	if err != nil || preview.Digest == "" || len(preview.Conflicts) != 0 || preview.Result == nil || !preview.KeepsAlias ||
		preview.Source.Name != "Road 2" || preview.Moved["parts"] != 1 || f.operations(t) != before {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	stranger := insertTestUser(t, db)
	if _, err := db.PreviewGearMerge(ctx, f.owner, primary, primary); !errors.Is(err, ErrGearMergeSelf) {
		t.Fatalf("merge with itself: %v", err)
	}
	foreign := insertGearForUsageTest(t, db, stranger, "Foreign")
	if _, err := db.PreviewGearMerge(ctx, f.owner, primary, foreign); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("gear of another account: %v", err)
	}
	if _, err := db.MergeGear(ctx, f.owner, primary, foreign, preview.Digest); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("digest for other gear: %v", err)
	}
	if _, err := db.UpdateGear(ctx, source, &model.GearUpdate{Name: new("Road two")}); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{preview.Digest, "0123abc", "a.b.c.d"} {
		if _, err := db.MergeGear(ctx, f.owner, primary, source, stale); err == nil || f.operations(t) != before+1 {
			t.Fatalf("digest %q confirmed a merge: %v", stale, err)
		}
	}
	if _, err := db.MergeGear(ctx, f.owner, primary, source, preview.Digest); reason(err) != GearMergeConflictChanged {
		t.Fatalf("stale confirmation: %v", err)
	}
	if preview, err = db.PreviewGearMerge(ctx, f.owner, primary, source); err != nil {
		t.Fatal(err)
	}
	// A repeated confirmation is answered with the recorded merge.
	for range 2 {
		if _, err := db.MergeGear(ctx, f.owner, primary, source, preview.Digest); err != nil {
			t.Fatalf("merge: %v", err)
		}
	}
	if n := f.sources(t)["merge/manual"]; n != 1 {
		t.Fatalf("journal has %d merges, want 1", n)
	}
	if now := f.place(t, part); now.GearID != primary {
		t.Fatalf("part of the duplicate is at %+v", now)
	}
	if g, err := db.GetGear(ctx, source); err != nil || g != nil {
		t.Fatalf("duplicate still listed: %+v %v", g, err)
	}
	if _, err := db.PreviewGearMerge(ctx, f.owner, primary, source); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("merged gear again: %v", err)
	}
}

// Obstacles the older preview knows are its conflicts. A merge that needs a
// decision names the open points instead.
func TestWorkshopCompatMergeObstacles(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	primary, source := f.bike(t, "Road", "bike.road"), f.bike(t, "Gravel", "bike.gravel")
	f.exec(t, `INSERT INTO automation_rules(user_id,name,is_active,conditions,actions) VALUES($1,'Commute',true,'[]',$2)`, f.owner,
		fmt.Sprintf(`[{"action":"set_gear","params":{"gear_id":%q}}]`, source))
	preview, err := db.PreviewGearMerge(ctx, f.owner, primary, source)
	slices.Sort(preview.Conflicts)
	if err != nil || !slices.Equal(preview.Conflicts, []string{GearMergeConflictRules, GearMergeConflictType}) ||
		len(preview.ConflictingRules) != 1 || preview.ConflictingRules[0].Name != "Commute" || preview.Digest != "" || preview.Result != nil {
		t.Fatalf("blocked preview: %+v %v", preview, err)
	}
	other := f.bike(t, "Road 2", "bike.road")
	at := time.Now().UTC()
	var changes []WorkshopChange
	for i, id := range []string{primary, other} {
		changes = append(changes, WorkshopChange{Kind: "opening", At: at, Order: int64(i), Target: WorkshopRef{Kind: workshop.GearTarget, ID: id},
			Data: json.RawMessage(fmt.Sprintf(`{"balances":{"distance_m":%d}}`, 1000*(i+1)))})
	}
	if _, err := db.commitWorkshopCompat(ctx, f.owner, changes); err != nil {
		t.Fatal(err)
	}
	_, err = db.PreviewGearMerge(ctx, f.owner, primary, other)
	wantConflict(t, WorkshopConflictReview, err)
	if _, issues := WorkshopConflictReason(err); !slices.Contains(workshopIssueCodes(issues), "mergeOpening") {
		t.Fatalf("open points: %+v", issues)
	}
	suggested, _ := f.suggestGearWithPart(t)
	_, err = db.PreviewGearMerge(ctx, f.owner, primary, suggested)
	wantConflict(t, WorkshopConflictHistory, err)
}

// Parts still suggested for the duplicate follow the merge and can be
// confirmed at the remaining item.
func TestWorkshopMergeMovesSuggestedParts(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	primary, source := f.bike(t, "Road", "bike.road"), f.bike(t, "Road 2", "bike.road")
	imported, err := db.ImportParts(ctx, f.owner, source, []ImportedEquipment{{Source: []string{"export", "Thing"}, Name: "Thing", Type: "other"}})
	if err != nil {
		t.Fatal(err)
	}
	part := imported[0].ID
	x := workshopMergeTest{t, db, f.owner}
	r := x.merge(WorkshopRef{Kind: "gear", ID: source}, primary, nil)
	preview, err := db.PreviewWorkshop(ctx, f.owner, r)
	if err != nil || len(preview.blocking()) != 0 || preview.Merge.Moved["parts"] != 1 {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, f.owner, r); err != nil {
		t.Fatal(err)
	}
	approve, err := workshopIdentityChange("approve", WorkshopRef{Kind: workshop.PartTarget, ID: part}, time.Now().UTC(), 1,
		workshop.IdentityInput{TypeKey: "bike.saddle", ApproveProposal: true})
	if err != nil {
		t.Fatal(err)
	}
	x.commit(approve)
	if at := f.snapshot(t).projection.Lifecycle.At(workshopPart(part), time.Now()); at.PresumedGearID != primary {
		t.Fatalf("confirmed part is presumed at %+v", at)
	}
}

func TestConversionBindingFollowsTheJournal(t *testing.T) {
	bike := workshopGear("bike")
	codes := func(p workshop.Projection) []string {
		return workshopIssueCodes((&workshopSnapshot{}).conversionBinding(p, bike))
	}
	recorded := &workshop.Takeover{Evidence: workshop.LegacyEvidence{Rotations: []workshop.LegacyRotation{{ID: "g", GearID: "bike"}}}}
	taken := *recorded
	taken.Rotations = &workshop.RotationBaseline{Groups: []workshop.RotationGroup{{ID: "g", GearID: "bike"}}}
	group := []workshop.RotationGroup{{ID: "g", GearID: "bike"}}
	for name, tc := range map[string]struct {
		p    workshop.Projection
		want int
	}{
		"not taken over":     {workshop.Projection{Legacy: recorded}, 1},
		"taken over":         {workshop.Projection{Legacy: &taken, Rotations: group}, 1},
		"dissolved since":    {workshop.Projection{Legacy: &taken}, 0},
		"set up since":       {workshop.Projection{Legacy: recorded, Rotations: group, Operations: []workshop.Operation{{Kind: "rotation", Target: bike}}}, 1},
		"rotation elsewhere": {workshop.Projection{Rotations: []workshop.RotationGroup{{ID: "h", GearID: "other"}}}, 0},
	} {
		if got := codes(tc.p); len(got) != tc.want || len(got) > 0 && got[0] != "conversionRotation" {
			t.Errorf("%s: %v", name, got)
		}
	}
}
