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
	var group, opID string
	for _, op := range p.Operations {
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			t.Fatal(err)
		}
		if op.Target.ID == next {
			group = e.Moves[0].CrankExchange
			opID = op.ID
		}
	}
	if group == "" || len(p.Operations) != 5 {
		t.Fatalf("missing group or independent movement: %+v", p.Operations)
	}
	x.saveBike(r)
	check := func(day int, cancelled bool) {
		t.Helper()
		s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, op := range s.projection.Operations {
			if s.projection.RecordedCrankExchange(op.ID) == group {
				count++
				if !op.At.Equal(x.day(day)) {
					t.Fatalf("partial change: %+v", op)
				}
			}
		}
		if cancelled && count != 0 || !cancelled && count != 4 {
			t.Fatalf("group has %d members", count)
		}
		if !x.bikeRow(other).At.DirectSince.Equal(at) {
			t.Fatal("independent side changed")
		}
		if cancelled {
			if x.bikeRow(meter).At.ParentID != left || x.bikeRow(left).At.ParentID != set || x.bikeRow(next).At.ParentID != "" ||
				s.projection.Identities[workshopPart(next)].Attributes["position.left_right"] != "right" {
				t.Fatal("cancel failed to restore arm, meter and side")
			}
			return
		}
		if !x.bikeRow(meter).At.DirectSince.Equal(x.day(day)) || x.bikeRow(left).At.State != workshop.StatusRetired ||
			s.projection.Identities[workshopPart(next)].Attributes["position.left_right"] != "left" {
			t.Fatal("missing transfer, retirement or side correction")
		}
	}
	check(10, false)
	bad := x.request(workshopMoves(x.day(12), next, workshop.Move{PartID: next, CrankExchange: group}))
	if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, bad); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("client supplied group: %v", err)
	}
	bad.Changes[0].Supersedes = opID
	if !slices.Contains(workshopIssueCodes(x.preview(bad).blocking()), crankGroupIssue) {
		t.Fatal("partial change allowed")
	}
	shift := workshopMoves(x.day(12), next, arm(next, workshop.BikeArmLeft))
	shift.Supersedes = opID
	x.saveBike(x.request(shift))
	check(12, false)
	if x.bikeRow(left).Lifetime[workshop.DistanceM].Value != 150000 || x.bikeRow(meter).Lifetime[workshop.DistanceM].Value != 570000 {
		t.Fatal("usage gap after correction")
	}
	period := x.mounting(meter, x.day(14), workshopMountingInput{Start: x.day(12), ParentID: next, Separate: true})
	if !slices.Contains(workshopIssueCodes(x.preview(period).blocking()), crankGroupIssue) {
		t.Fatal("separate period accepted")
	}
	period = x.mounting(meter, x.day(14), workshopMountingInput{Start: x.day(12), ParentID: next})
	x.saveBike(period)
	check(14, false)
	x.checkCrankArchive(group, meter, next)
	x.saveBike(x.request(workshopMoves(x.day(15), meter, workshop.Move{PartID: meter, ParentID: set})))
	blocked := x.mounting(next, x.day(16), workshopMountingInput{Start: x.day(14), ParentID: set, Slot: workshop.BikeArmLeft})
	if !slices.Contains(workshopIssueCodes(x.preview(blocked).blocking()), crankGroupIssue) {
		t.Fatal("crossed later meter transfer")
	}
	x.saveBike(x.request(WorkshopChange{Kind: "cancel", At: x.day(17), Target: workshopPartRef(meter), Supersedes: x.entry(meter, x.day(15)), Data: json.RawMessage(`{}`)}))
	x.saveBike(x.request(WorkshopChange{Kind: "cancel", At: x.day(18), Target: workshopPartRef(meter), Supersedes: x.entry(meter, x.day(14)), Data: json.RawMessage(`{}`)}))
	check(0, true)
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

func TestWorkshopCrankInterdependentCorrection(t *testing.T) {
	x := newWorkshopSwapTest(t)
	first, second := x.part("bike.crank_arms", "First"), x.part("bike.crank_arms", "Second")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	one, two := x.part("bike.power_meter", "One"), x.part("bike.power_meter", "Two")
	arm := func(id, parent string) workshop.Move {
		return workshop.Move{PartID: id, ParentID: parent, Slot: workshop.BikeArmLeft}
	}
	x.commit(workshopMoves(x.day(2), a, arm(a, first), arm(b, second), workshop.Move{PartID: one, ParentID: a}, workshop.Move{PartID: two, ParentID: b}))
	r := x.request(workshopMoves(x.day(6), a, arm(a, second), arm(b, first)), workshopMoves(x.day(6), one, workshop.Move{PartID: one, ParentID: b}), workshopMoves(x.day(6), two, workshop.Move{PartID: two, ParentID: a}))
	result := x.saveBike(r)
	primary := x.part("bike.power_meter", "Primary")
	x.confirm(x.merge(workshopPartRef(one), primary, nil))
	move := x.mounting(b, x.day(8), workshopMountingInput{Start: x.day(6), ParentID: first, Slot: workshop.BikeArmLeft})
	corrected := x.saveBike(move)
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	group := s.projection.RecordedCrankExchange(result.OperationIDs[0])
	if group == "" || len(corrected.OperationIDs) != 3 {
		t.Fatalf("expected one group, got %q with %d entries", group, len(corrected.OperationIDs))
	}
	for _, id := range corrected.OperationIDs {
		if s.projection.RecordedCrankExchange(id) != group {
			t.Fatal("correction lost its group after merge")
		}
	}
	for _, part := range []string{a, b, primary, two} {
		if !x.bikeRow(part).At.DirectSince.Equal(x.day(8)) {
			t.Fatal("dependent move left behind")
		}
	}
	x.saveBike(x.request(WorkshopChange{Kind: "cancel", At: x.day(10), Target: workshopPartRef(primary), Supersedes: x.entry(primary, x.day(8)), Data: json.RawMessage(`{}`)}))
	for _, part := range []string{a, b, primary, two} {
		if !x.bikeRow(part).At.DirectSince.Equal(x.day(2)) {
			t.Fatal("partial cancellation")
		}
	}
}

func TestWorkshopCrankDifferentRequests(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, ParentID: set, Slot: workshop.BikeArmLeft}))
	x.commit(workshopMoves(x.day(4), a, workshop.Move{PartID: a}))
	x.commit(workshopMoves(x.day(4), b, workshop.Move{PartID: b, ParentID: set, Slot: workshop.BikeArmLeft}))
	x.saveBike(x.mounting(b, x.day(6), workshopMountingInput{Start: x.day(4), ParentID: set, Slot: workshop.BikeArmLeft}))
	if !x.mounts()[a][0][1].Equal(x.day(4)) {
		t.Fatal("grouped two separate requests")
	}
}

func TestWorkshopCrankCancellationProtectsLaterRemoval(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, ParentID: set, Slot: workshop.BikeArmLeft}))
	swap := x.commit(workshopMoves(x.day(4), a, workshop.Move{PartID: a}, workshop.Move{PartID: b, ParentID: set, Slot: workshop.BikeArmLeft}))
	x.commit(workshopMoves(x.day(6), b, workshop.Move{PartID: b}))
	undo := x.request(WorkshopChange{Kind: "cancel", At: x.day(7), Target: workshopPartRef(a), Supersedes: swap.OperationIDs[0], Data: json.RawMessage(`{}`)})
	if !slices.Contains(workshopIssueCodes(x.preview(undo).blocking()), crankGroupIssue) {
		t.Fatal("cancellation orphaned the later removal")
	}
	earlier := x.request(workshopMoves(x.day(3), a, workshop.Move{PartID: a}))
	if !slices.Contains(workshopIssueCodes(x.preview(earlier).blocking()), crankGroupIssue) {
		t.Fatal("earlier removal orphaned the exchange")
	}
}

func TestWorkshopCrankOrderedExchange(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	meter := x.part("bike.power_meter", "Meter")
	at := x.day(3)
	arm := func(id string) workshop.Move {
		return workshop.Move{PartID: id, ParentID: set, Slot: workshop.BikeArmLeft}
	}
	x.commit(workshopMoves(at, a, arm(a), workshop.Move{PartID: meter, ParentID: a}))
	r := x.request(workshopMoves(at, a, workshop.Move{PartID: a}, arm(b)))
	x.bikeAnswer(&r, "bikeCrankMeter", meter, "transfer")
	p := x.preview(r)
	e, err := workshop.DecodeEffects(p.Operations[0])
	if err != nil || len(e.Moves) != 3 || e.Moves[0].CrankExchange == "" || e.Moves[2].CrankExchange != e.Moves[0].CrankExchange {
		t.Fatalf("missing ordered group: %+v %v", e, err)
	}
	swap := x.saveBike(r)
	x.commit(workshopMoves(at, b, workshop.Move{PartID: b}))
	shift := workshopMoves(x.day(6), a, e.Moves...)
	shift.Supersedes = swap.OperationIDs[0]
	if q := x.preview(x.request(shift)); !slices.Contains(workshopIssueCodes(q.blocking()), crankGroupIssue) {
		t.Fatalf("crossed same-time removal: %+v", q.Issues)
	}
	other := x.part("bike.power_meter", "Other")
	anchor := x.commit(workshopMoves(at, other, workshop.Move{PartID: other, ParentID: set}))
	shift.At, shift.BeforeID = at, anchor.OperationIDs[0]
	if q := x.preview(x.request(shift)); !slices.Contains(workshopIssueCodes(q.blocking()), crankGroupIssue) {
		t.Fatalf("reordered exchange past removal: %+v", q.Issues)
	}
}

func TestWorkshopCrankCorrectionKeepsMeterAndEditedReason(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	meter := x.part("bike.power_meter", "Meter")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, ParentID: set, Slot: workshop.BikeArmLeft}, workshop.Move{PartID: meter, ParentID: a}))
	r := x.request(workshopMoves(x.day(4), a, workshop.Move{PartID: a}), workshopMoves(x.day(4), b, workshop.Move{PartID: b, ParentID: set, Slot: workshop.BikeArmLeft}))
	x.bikeAnswer(&r, "bikeCrankMeter", meter, "stay")
	swap := x.saveBike(r)
	reasons := []string{"Removed for inspection", "Installed spare"}
	for i, reason := range reasons {
		c := &r.Changes[i]
		c.At, c.Supersedes = x.day(5), swap.OperationIDs[i]
		var e workshop.Effects
		if err := json.Unmarshal(c.Data, &e); err != nil {
			t.Fatal(err)
		}
		e.Reason = reason
		c.Data, _ = json.Marshal(e)
	}
	change := x.request(r.Changes...)
	p := x.preview(change)
	if len(p.Operations) != 2 || len(p.blocking()) != 0 {
		t.Fatalf("correction %+v", p.Issues)
	}
	for i, op := range p.Operations {
		if got, err := workshop.DecodeEffects(op); err != nil || got.Reason != reasons[i] {
			t.Fatalf("reason %q: %v", got.Reason, err)
		}
	}
	x.saveBike(change)
	if m := x.bikeRow(meter).At; m.ParentID != a || !m.DirectSince.Equal(x.day(2)) {
		t.Fatalf("meter %+v", m)
	}
}

func TestWorkshopCrankCorrectionChangedMeter(t *testing.T) {
	x := newWorkshopSwapTest(t)
	set := x.part("bike.crank_arms", "Set")
	a, b := x.part("bike.crank_arm", "A"), x.part("bike.crank_arm", "B")
	meter := x.part("bike.power_meter", "Meter")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, ParentID: set, Slot: workshop.BikeArmLeft}))
	change := workshopMoves(x.day(10), a, workshop.Move{PartID: a}, workshop.Move{PartID: b, ParentID: set, Slot: workshop.BikeArmLeft})
	swap := x.commit(change)
	x.commit(workshopMoves(x.day(11), meter, workshop.Move{PartID: meter, ParentID: a}))
	change.At, change.Supersedes = x.day(12), swap.OperationIDs[0]
	if q := x.preview(x.request(change)); !slices.Contains(workshopIssueCodes(q.blocking()), crankGroupIssue) {
		t.Fatalf("new meter silently inherited a decision: %+v", q.Issues)
	}
}
