package database

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopCrankCorrection(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	left, right := x.part("bike.crank_arm", "Left"), x.part("bike.crank_arm", "Right")
	next := x.commit(x.create("part", "spare", `{"typeKey":"bike.crank_arm","name":"Spare","attributes":{"position.left_right":"right"}}`)).References["spare"].ID
	other := x.part("bike.crank_arm", "Second")
	meter := x.part("bike.power_meter", "Meter")
	arm := func(id, side string) workshop.Move { return workshop.Move{PartID: id, ParentID: set, Slot: side} }
	x.saveBike(x.request(workshopMoves(x.day(2), set,
		workshop.Move{PartID: set, GearID: x.bike, Slot: workshop.BikeCrank},
		arm(left, workshop.BikeArmLeft), arm(right, workshop.BikeArmRight), workshop.Move{PartID: meter, ParentID: left})))
	at := x.day(10)
	r := x.request(
		workshopMoves(at, left, workshop.Move{PartID: left}, workshop.Move{PartID: right}, arm(other, workshop.BikeArmRight)),
		workshopMoves(at, next, arm(next, workshop.BikeArmLeft)),
		workshopMoves(at, meter, workshop.Move{PartID: meter, ParentID: next}),
		WorkshopChange{Kind: "status", Target: workshopPartRef(left), At: at, Data: json.RawMessage(`{"state":"retired"}`)})
	x.bikeAnswer(&r, "bikeSideMismatch", next, "correct")
	p := x.preview(r)
	var group string
	for _, op := range p.Operations {
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			t.Fatal(err)
		}
		if op.Target.ID == next {
			group = e.Moves[0].CrankExchange
		}
	}
	if group == "" || len(p.Operations) != 5 {
		t.Fatalf("missing group or independent movement: %+v", p.Operations)
	}
	x.saveBike(r)
	bad := x.request(workshopMoves(x.day(12), next, workshop.Move{PartID: next, CrankExchange: group}))
	if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, bad); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("client supplied group: %v", err)
	}
	x.checkCrankArchive(group, meter, next)

}

func (x workshopSwapTest) checkCrankArchive(group, meter, next string) {
	t := x.t
	t.Helper()
	ctx := t.Context()
	history, err := loadWorkshopOperations(ctx, x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	target := insertTestUser(t, x.db)
	tx, err := x.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids := map[string]string{x.owner: target}
	counts := map[string]int{}
	var items []workshop.Identity
	for i, op := range history {
		counts[op.RequestID]++
		history[i], err = workshop.RemapOperation(op, func(kind, key string) (string, error) {
			if ids[key] == "" {
				ids[key] = uuid.NewString()
			}
			return ids[key], nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if op.Kind == "create" {
			e, err := workshop.DecodeEffects(history[i])
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, *e.Identity)
		}
	}
	var receipts []WorkshopReceipt
	for key, n := range counts {
		receipts = append(receipts, WorkshopReceipt{ID: key, RecordedAt: time.Now(), Count: n})
	}
	if err := insertWorkshopIdentities(ctx, tx, target, items); err != nil {
		t.Fatal(err)
	}
	if err := LockWorkshopRestoreTx(ctx, tx, target); err != nil {
		t.Fatal(err)
	}
	broken := slices.Clone(history)
	for i, op := range broken {
		if op.Kind == "move" && op.Target.ID == ids[meter] {
			e, err := workshop.DecodeEffects(op)
			if err != nil {
				t.Fatal(err)
			}
			e.Moves[0].CrankExchange = ""
			broken[i].Data, err = json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := RestoreWorkshopJournal(ctx, tx, target, receipts, broken); err == nil {
		t.Fatal("restored incomplete group")
	}
	if _, err := RestoreWorkshopJournal(ctx, tx, target, receipts, history); err != nil {
		t.Fatal(err)
	}
	s, err := loadWorkshopSnapshot(ctx, tx, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range s.projection.Operations {
		if op.Target.ID == ids[meter] && op.Kind == "move" && s.projection.RecordedCrankExchange(op.ID) == group &&
			s.projection.RecordedMoves(op.ID)[0].ParentID == ids[next] {
			return
		}
	}
	t.Fatal("restored transfer lost its group")
}
