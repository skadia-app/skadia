package database

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) snapshot(t *testing.T) *workshopSnapshot {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// place returns where a part is now; an empty one is off everything.
func (f takeoverFixture) place(t *testing.T, part string) workshop.DirectSpan {
	t.Helper()
	d := workshopDraft{s: f.snapshot(t)}
	now, _ := d.place(part)
	return now
}

func (f takeoverFixture) part(t *testing.T, gear, name, typeKey string) string {
	t.Helper()
	c, err := f.db.CreateComponent(t.Context(), gear, &model.GearComponentCreate{Name: name, Type: typeKey})
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func TestWorkshopCompatRemoveAndTransferPart(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	other := insertGearForUsageTest(t, db, f.owner, "Reserve")
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	part := f.part(t, f.gear, "Saddle", "bike.saddle")
	if err := db.TransferComponent(ctx, part, f.gear, other); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if got := f.place(t, part); got.GearID != other {
		t.Fatalf("after the transfer: %+v", got)
	}
	before := f.operations(t)
	if err := db.TransferComponent(ctx, part, other, other); err != nil || f.operations(t) != before {
		t.Fatalf("a transfer to the same gear records nothing: %v", err)
	}
	if err := db.RemoveComponent(ctx, part); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if got := f.place(t, part); got.PartID != "" || f.state(t, workshopPart(part)) != workshop.StatusStored {
		t.Fatalf("after the removal: %+v", got)
	}
	// A part in stock has no gear to come from.
	e, err := db.GetComponentTransferEligibilityOwnerVerified(ctx, part, f.gear)
	if err != nil || e.FromGearID != "" || e.Component.TypeKey != "bike.saddle" {
		t.Fatalf("stored part: %+v %v", e, err)
	}
	if err := db.TransferComponent(ctx, part, "", f.gear); err != nil || f.place(t, part).GearID != f.gear {
		t.Fatalf("mount from stock: %v", err)
	}
	if files, err := db.DeleteComponent(ctx, f.owner, part); err != nil || len(files) > 0 {
		t.Fatalf("delete: %v %v", files, err)
	}
	if f.place(t, part).PartID != "" || f.state(t, workshopPart(part)) != workshop.StatusRetired {
		t.Fatal("a deleted part leaves the gear and is retired")
	}
	wantConflict(t, WorkshopConflictHistory, db.TransferComponent(ctx, part, "", other))
	if err := db.RemoveComponent(ctx, part); !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("remove a retired part: %v", err)
	}
	if _, err := db.DeleteComponent(ctx, insertTestUser(t, db), part); !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("part of another account: %v", err)
	}
}

func TestWorkshopCompatDeleteGear(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	for range 2 {
		if files, err := db.DeleteGear(t.Context(), f.owner, f.gear); err != nil || len(files) > 0 {
			t.Fatalf("delete: %v %v", files, err)
		}
	}
	if got := f.sources(t); f.state(t, workshopGear(f.gear)) != workshop.StatusRetired || got["status/manual"] != 1 {
		t.Fatalf("journal: %v", got)
	}
	if _, err := db.DeleteGear(t.Context(), insertTestUser(t, db), f.gear); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("gear of another account: %v", err)
	}
}

func TestWorkshopCompatSwapPart(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	swap := func(slot, old, name, when string) (*SwapComponentResult, error) {
		return db.SwapGearComponent(ctx, f.owner, f.gear, slot, &old, &model.GearComponentCreate{Name: name, Type: "bike.saddle"}, &when, new("worn"))
	}
	first, err := swap("saddle", "", "Saddle A", "")
	if err != nil || first.RetiredComponentID != nil {
		t.Fatalf("first part: %+v %v", first, err)
	}
	if got := f.place(t, first.NewComponentID); got.GearID != f.gear || got.Slot != "saddle" {
		t.Fatalf("first place: %+v", got)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	second, err := swap("saddle", first.NewComponentID, "Saddle B", today)
	if err != nil || second.RetiredComponentID == nil || *second.RetiredComponentID != first.NewComponentID {
		t.Fatalf("swap: %+v %v", second, err)
	}
	if got := f.place(t, second.NewComponentID); got.GearID != f.gear || got.Slot != "saddle" {
		t.Fatalf("second place: %+v", got)
	}
	if f.place(t, first.NewComponentID).PartID != "" || f.state(t, workshopPart(first.NewComponentID)) != workshop.StatusRetired {
		t.Fatal("the old part is still in use")
	}
	var kind, reason string
	if err := db.Pool.QueryRow(ctx, `SELECT kind,payload->>'reason' FROM workshop_operations WHERE user_id=$1 AND id=$2`, f.owner, second.SwapEventID).Scan(&kind, &reason); err != nil || kind != "move" || reason != "worn" {
		t.Fatalf("swap event %q %q %v", kind, reason, err)
	}
	_, err = swap("saddle", second.NewComponentID, "Saddle C", "2020-01-02")
	wantConflict(t, WorkshopConflictHistory, err)
	if _, err = swap("saddle", first.NewComponentID, "Saddle C", ""); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("a part that is not on the gear: %v", err)
	}
	_, err = swap("saddle", "", "Saddle C", "")
	wantConflict(t, WorkshopConflictMount, err)
}

// The new part of a swap gets the stated position, before and after the parts
// are kept in the workshop. The old one gives it up.
func TestSwapGivesPosition(t *testing.T) {
	db := mapLayerTestDB(t)
	for _, switched := range []bool{false, true} {
		t.Run(fmt.Sprintf("switched=%v", switched), func(t *testing.T) {
			f := newTakeoverFixture(t, db)
			if switched {
				f = switchedCompatFixture(t, db)
			}
			place := func(id string) (slot, parent string) {
				t.Helper()
				if err := db.Pool.QueryRow(t.Context(), `SELECT coalesce(slot_key,''),coalesce(parent_component_id::text,'') FROM gear_components WHERE id=$1`, id).Scan(&slot, &parent); err != nil {
					t.Fatal(err)
				}
				return slot, parent
			}
			swap := func(slot, typ string, old, parent *string) string {
				t.Helper()
				result, err := db.SwapGearComponent(t.Context(), f.owner, f.gear, slot, old, &model.GearComponentCreate{Name: "Part", Type: typ, ParentComponentID: parent}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				return result.NewComponentID
			}
			wheel := swap("wheel_front", "bike.wheel", nil, nil)
			tire := swap("tire", "bike.tire", nil, &wheel)
			next := swap("tire", "bike.tire", &tire, nil)
			if slot, _ := place(wheel); slot != "wheel_front" {
				t.Errorf("first part: position %q", slot)
			}
			if slot, parent := place(next); slot != "tire" || parent != wheel {
				t.Errorf("new part: position %q on %q", slot, parent)
			}
			if slot, _ := place(tire); slot != "" {
				t.Errorf("old part still at %q", slot)
			}
		})
	}
}

// Gear with a layout names the position of a part itself when only one takes
// it. Where it offers several, or another part is there, the user chooses.
func TestWorkshopCompatSettlesPosition(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	f.exec(t, `UPDATE gear SET attributes='{"bike.speeds":12,"bike.drivetrain_type":"chain_derailleur"}' WHERE id=$1`, f.gear)
	chains := []string{insertComponentForUsageTest(t, db, f.gear, "Chain A"), insertComponentForUsageTest(t, db, f.gear, "Chain B")}
	f.exec(t, `UPDATE gear_components SET type_key='bike.chain',attributes='{"bike.speeds":12}' WHERE gear_id=$1`, f.gear)
	// A rotation makes the takeover record the layout of the gear.
	if _, err := db.CreateChainRotation(ctx, f.owner, f.gear, &ChainRotationGroupCreate{Name: "Road", ComponentIDs: chains}); err != nil {
		t.Fatal(err)
	}
	other := insertGearForUsageTest(t, db, f.owner, "Reserve")
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	if f.snapshot(t).projection.DefinitionAt(workshopGear(f.gear), time.Now()).Template == nil {
		t.Fatal("the gear has no layout")
	}
	saddle := f.part(t, f.gear, "Saddle", "bike.saddle")
	slot := f.place(t, saddle).Slot
	if slot == "" {
		t.Fatal("no position for the saddle")
	}
	_, err := db.CreateComponent(ctx, f.gear, &model.GearComponentCreate{Name: "Saddle B", Type: "bike.saddle"})
	wantConflict(t, WorkshopConflictMount, err)
	spare := f.part(t, other, "Saddle C", "bike.saddle")
	wantConflict(t, WorkshopConflictMount, db.TransferComponent(ctx, spare, other, f.gear))
	if err := db.RemoveComponent(ctx, saddle); err != nil {
		t.Fatal(err)
	}
	if err := db.TransferComponent(ctx, spare, other, f.gear); err != nil || f.place(t, spare).Slot != slot {
		t.Fatalf("transfer to the free position: %+v %v", f.place(t, spare), err)
	}
	_, err = db.CreateComponent(ctx, f.gear, &model.GearComponentCreate{Name: "Tyre", Type: "bike.tire"})
	if !IsWorkshopPreviewRequired(err) {
		t.Fatalf("two positions for a tyre: %v", err)
	}
}
