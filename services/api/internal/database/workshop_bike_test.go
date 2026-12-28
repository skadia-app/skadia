package database

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (x workshopSwapTest) bikeAnswer(r *WorkshopRequest, code, id, choice string) {
	x.t.Helper()
	p := x.preview(*r)
	for _, issue := range p.blocking() {
		if issue.Code == code && issue.Target.ID == id && slices.Contains(issue.Choices, choice) {
			if r.Decisions == nil {
				r.Decisions = map[string]string{}
			}
			r.Decisions[issue.Key] = choice
			return
		}
	}
	x.t.Fatalf("missing %s for %s: %+v", code, id, p.Issues)
}

func (x workshopSwapTest) saveBike(r WorkshopRequest) WorkshopResult {
	x.t.Helper()
	p := x.preview(r)
	if len(p.blocking()) != 0 {
		x.t.Fatalf("blocked: %+v", p.Issues)
	}
	r.Digest = p.Digest
	result, err := x.db.CommitWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatal(err)
	}
	replay, err := x.db.CommitWorkshop(x.t.Context(), x.owner, r)
	if err != nil || replay.Revision != result.Revision {
		x.t.Fatalf("retry %v %v", replay, err)
	}
	return result
}

func (x workshopSwapTest) bikeRow(id string) WorkshopRow {
	x.t.Helper()
	v, err := x.db.WorkshopView(x.t.Context(), x.owner, WorkshopQuery{Part: id})
	if err != nil || v.Part == nil {
		x.t.Fatalf("view: %v", err)
	}
	return *v.Part
}

func TestWorkshopBikeSwap(t *testing.T) {
	x := newWorkshopSwapTest(t)
	bar := x.part("bike.handlebar", "Bar")
	next := x.part("bike.handlebar", "Next")
	left := x.part("bike.trigger", "Left")
	right := x.part("bike.shift_brake_lever", "Right")
	replacement := x.part("bike.shift_lever", "Other")
	x.commit(workshopMoves(x.day(2), bar,
		workshop.Move{PartID: bar, GearID: x.bike, Slot: "handlebar"},
		workshop.Move{PartID: left, ParentID: bar, Slot: workshop.BikeLeft},
		workshop.Move{PartID: right, GearID: x.bike, Slot: workshop.BikeRight},
		workshop.Move{PartID: replacement, ParentID: next, Slot: workshop.BikeRight}))
	if row := x.bikeRow(next); len(row.BikeSlots) != 2 {
		t.Fatalf("stored handlebar %+v", row.BikeSlots)
	}
	if row := x.bikeRow(replacement); row.At.GearID != "" || row.At.BikePosition != workshop.BikeRight {
		t.Fatalf("storage %+v", row.At)
	}
	r := x.request(workshopMoves(x.day(12), next, workshop.Move{PartID: bar}, workshop.Move{PartID: next, GearID: x.bike, Slot: "handlebar"}))
	x.bikeAnswer(&r, "bikeHandlebar", left, "transfer")
	x.bikeAnswer(&r, "bikeDirect", right, "stay")
	x.bikeAnswer(&r, "bikeConflict", right, "store")
	x.saveBike(r)
	if row := x.bikeRow(left); row.At.ParentID != next || !row.At.DirectSince.Equal(x.day(12)) || !row.At.Since.Equal(x.day(2)) {
		t.Fatalf("transferred %+v", row.At)
	}
	if row := x.bikeRow(right); row.At.GearID != "" {
		t.Fatalf("removed %+v", row.At)
	}
	if row := x.bikeRow(replacement); row.At.GearID != x.bike || !row.At.Since.Equal(x.day(12)) {
		t.Fatalf("incoming %+v", row.At)
	}
}

func TestWorkshopBikePlaceAndSide(t *testing.T) {
	x := newWorkshopSwapTest(t)
	id := x.commit(x.create("part", "lever", `{"name":"Lever","typeKey":"bike.shift_lever","attributes":{"position.left_right":"left"}}`)).References["lever"].ID
	part := x.part("bike.frame", "Frame")
	for _, m := range []workshop.Move{{PartID: id, GearID: x.bike}, {PartID: id, GearID: x.bike, Slot: "shift_lever"}, {PartID: id, ParentID: part, Slot: workshop.BikeRight}, {PartID: id, GearID: x.bike, Slot: workshop.BikeLeft, BikePosition: workshop.BikeRight}} {
		if p := x.preview(x.request(workshopMoves(x.day(5), id, m))); !slices.Contains(workshopIssueCodes(p.blocking()), "bikePlace") {
			t.Fatalf("invalid %+v: %+v", m, p.Issues)
		}
	}
	r := x.request(workshopMoves(x.day(6), id, workshop.Move{PartID: id, GearID: x.bike, Slot: workshop.BikeRight}))
	x.bikeAnswer(&r, "bikeSideMismatch", id, "correct")
	x.saveBike(r)
	if row := x.bikeRow(id); row.At.Position != workshop.BikeRight || row.Attributes["position.left_right"] != "right" {
		t.Fatalf("metadata %+v, %+v", row.At, row.Attributes)
	}
	impostor := x.part("bike.trigger", "Trigger")
	r = x.request(workshopMoves(x.day(8), impostor, workshop.Move{PartID: impostor, GearID: x.bike, Slot: workshop.BikeRight}))
	x.bikeAnswer(&r, "bikeConflict", id, "store")
	x.saveBike(r)
	if row := x.bikeRow(id); row.At.GearID != "" {
		t.Fatal("old shifter still mounted")
	}
}

// Seed a pre-position journal entry without teaching any writer to create it.
func (x workshopSwapTest) oldLever() string {
	id := x.part("bike.shift_lever", "Original")
	op := x.commit(workshopMoves(x.day(3), id, workshop.Move{PartID: id, GearID: x.bike, Slot: workshop.BikeLeft}))
	data, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: id, GearID: x.bike}}})
	x.run("UPDATE workshop_operations SET payload=$1 WHERE user_id=$2 AND id=$3", data, x.owner, op.OperationIDs[0])
	return id
}

func TestWorkshopBikePrecision(t *testing.T) {
	x := newWorkshopSwapTest(t)
	id := x.oldLever()
	before := x.bikeRow(id)
	r := x.mounting(id, x.day(14), workshopMountingInput{Start: x.day(3), GearID: x.bike, BikePosition: workshop.BikeLeft, PositionReason: "precision"})
	x.saveBike(r)
	row := x.bikeRow(id)
	if row.At.BikePosition != workshop.BikeLeft || !row.At.Since.Equal(x.day(3)) || !row.At.DirectSince.Equal(x.day(3)) || row.SinceMount[workshop.DistanceM].Value != before.SinceMount[workshop.DistanceM].Value || before.SinceMount[workshop.DistanceM].Value != 570000 {
		t.Fatalf("clarification %+v %+v", row.At, row.SinceMount)
	}
}

func TestWorkshopBikePairAndUndo(t *testing.T) {
	x := newWorkshopSwapTest(t)
	old := x.oldLever()
	next := x.part("bike.trigger", "New")
	r := x.request(workshopMoves(x.day(14), next, workshop.Move{PartID: next, GearID: x.bike, Slot: workshop.BikeRight}))
	x.bikeAnswer(&r, "bikeUnclear", old, "pairLeft")
	saved := x.saveBike(r)
	if row := x.bikeRow(old); row.At.BikePosition != workshop.BikeLeft || row.Attributes["quantity"] != float64(1) || !row.At.Since.Equal(x.day(3)) {
		t.Fatalf("pair %+v %+v", row.At, row.Attributes)
	}
	x.commit(WorkshopChange{Kind: "cancel", At: time.Now().UTC(), Target: workshopPartRef(next), Data: json.RawMessage(`{}`), Supersedes: saved.OperationIDs[0]})
	if row := x.bikeRow(old); row.At.BikePosition != "" || row.Attributes["quantity"] != nil {
		t.Fatalf("undo %+v %+v", row.At, row.Attributes)
	}
	if row := x.bikeRow(next); row.At.GearID != "" {
		t.Fatal("partial undo")
	}
}

func TestWorkshopBikeTwoBars(t *testing.T) {
	x := newWorkshopSwapTest(t)
	other := x.commit(x.create("gear", "secondBike", `{"name":"Spare","typeKey":"bike.road","templateKey":"bike"}`)).References["secondBike"].ID
	a, b := x.part("bike.handlebar", "A"), x.part("bike.handlebar", "B")
	l, r := x.part("bike.trigger", "One"), x.part("bike.trigger", "Two")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, GearID: x.bike, Slot: "handlebar"}, workshop.Move{PartID: b, GearID: other, Slot: "handlebar"}, workshop.Move{PartID: l, ParentID: a, Slot: workshop.BikeLeft}, workshop.Move{PartID: r, ParentID: b, Slot: workshop.BikeLeft}))
	request := x.request(workshopMoves(x.day(12), a, workshop.Move{PartID: a, GearID: other, Slot: "handlebar"}, workshop.Move{PartID: b, GearID: x.bike, Slot: "handlebar"}))
	x.bikeAnswer(&request, "bikeHandlebar", l, "transfer")
	x.bikeAnswer(&request, "bikeHandlebar", r, "transfer")
	x.saveBike(request)
	for _, expected := range []struct{ id, bar, gear string }{{l, b, x.bike}, {r, a, other}} {
		at := x.bikeRow(expected.id).At
		if at.ParentID != expected.bar || at.GearID != expected.gear || !at.DirectSince.Equal(x.day(12)) || !at.Since.Equal(x.day(2)) {
			t.Fatalf("swap %s: %+v", expected.id, at)
		}
	}
}

func TestWorkshopBikeFrameSwap(t *testing.T) {
	x := newWorkshopSwapTest(t)
	a, b := x.part("bike.frame", "A"), x.part("bike.frame", "B")
	crank, bearing := x.part("bike.crank_arms", "Crankset"), x.part("bike.bottom_bracket", "Bracket")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, GearID: x.bike, Slot: "frame"}, workshop.Move{PartID: crank, ParentID: a, Slot: workshop.BikeCrank}, workshop.Move{PartID: bearing, GearID: x.bike, Slot: workshop.BikeBracket}))
	request := x.request(workshopMoves(x.day(12), a, workshop.Move{PartID: a}, workshop.Move{PartID: b, GearID: x.bike, Slot: "frame"}))
	x.bikeAnswer(&request, "bikeHandlebar", crank, "transfer")
	x.bikeAnswer(&request, "bikeDirect", bearing, "stay")
	x.saveBike(request)
	if at := x.bikeRow(crank).At; at.ParentID != b || !at.Since.Equal(x.day(2)) || !at.DirectSince.Equal(x.day(12)) {
		t.Fatalf("crankset %+v", at)
	}
	if at := x.bikeRow(bearing).At; at.ParentID != "" || !at.DirectSince.Equal(x.day(2)) {
		t.Fatalf("bracket %+v", at)
	}
}

func TestWorkshopBikeCorrectOldPlace(t *testing.T) {
	x := newWorkshopSwapTest(t)
	frame, id := x.part("bike.frame", "Frame"), x.part("bike.shift_lever", "Lever")
	op := x.commit(workshopMoves(x.day(3), id, workshop.Move{PartID: id, GearID: x.bike, Slot: workshop.BikeLeft}))
	m := workshop.Move{PartID: id, ParentID: frame}
	data, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{m}})
	x.run("UPDATE workshop_operations SET payload=$1 WHERE user_id=$2 AND id=$3", data, x.owner, op.OperationIDs[0])
	x.saveBike(x.mounting(id, x.day(4), workshopMountingInput{Start: x.day(3), ParentID: frame}))
	x.saveBike(x.mounting(id, x.day(6), workshopMountingInput{Start: x.day(4), ParentID: frame, BikePosition: workshop.BikeLeft, PositionReason: "precision"}))
	x.commit(workshopMoves(x.day(8), id, workshop.Move{PartID: id}))
	if p := x.preview(x.request(workshopMoves(x.day(9), id, m))); !slices.Contains(workshopIssueCodes(p.blocking()), "bikePlace") {
		t.Fatalf("new mount: %+v", p.Issues)
	}
}

func TestWorkshopBikeMergeCompetingShifters(t *testing.T) {
	x := newWorkshopSwapTest(t)
	other := x.commit(x.create("gear", "secondBike", `{"name":"Spare","typeKey":"bike.road","templateKey":"bike"}`)).References["secondBike"].ID
	a, b, bar := x.part("bike.trigger", "One"), x.part("bike.shift_lever", "Two"), x.part("bike.handlebar", "Bar")
	x.commit(workshopMoves(x.day(2), a,
		workshop.Move{PartID: a, GearID: x.bike, Slot: workshop.BikeRight},
		workshop.Move{PartID: bar, GearID: other, Slot: "handlebar"},
		workshop.Move{PartID: b, ParentID: bar, Slot: workshop.BikeRight}))
	p := x.preview(x.merge(WorkshopRef{Kind: "gear", ID: other}, x.bike, nil))
	if !slices.Contains(workshopIssueCodes(p.blocking()), "bikeConflict") {
		t.Fatalf("merge: %+v", p.Issues)
	}
}

func TestWorkshopBikeStoredPastPrecision(t *testing.T) {
	x := newWorkshopSwapTest(t)
	bar, id := x.part("bike.handlebar", "Bar"), x.part("bike.trigger", "Lever")
	op := x.commit(workshopMoves(x.day(3), id, workshop.Move{PartID: id, ParentID: bar, Slot: workshop.BikeLeft}))
	data, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: id, ParentID: bar}}})
	x.run("UPDATE workshop_operations SET payload=$1 WHERE user_id=$2 AND id=$3", data, x.owner, op.OperationIDs[0])
	x.commit(workshopMoves(x.day(8), id, workshop.Move{PartID: id}))
	row := x.bikeRow(id)
	if len(row.StoredAttachments) != 1 || row.StoredAttachments[0].Carrier != "Bar" {
		t.Fatalf("stored %+v", row.StoredAttachments)
	}
	d := row.StoredAttachments[0]
	x.saveBike(x.mounting(id, x.day(6), workshopMountingInput{Start: d.Start, ParentID: d.ParentID, Until: d.End, BikePosition: workshop.BikeLeft, PositionReason: "precision"}))
	if row = x.bikeRow(id); len(row.StoredAttachments) != 0 || row.At.ParentID != "" || row.Lifetime[workshop.DistanceM].Value != 0 {
		t.Fatalf("after: %+v", row.At)
	}
}

func TestWorkshopBikeClarificationCannotJumpToPreviousMount(t *testing.T) {
	x := newWorkshopSwapTest(t)
	id := x.oldLever()
	x.commit(workshopMoves(x.day(5), id, workshop.Move{PartID: id}))
	op := x.commit(workshopMoves(x.day(8), id, workshop.Move{PartID: id, GearID: x.bike, Slot: workshop.BikeRight}))
	m := workshop.Move{PartID: id, GearID: x.bike}
	data, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{m}})
	x.run("UPDATE workshop_operations SET payload=$1 WHERE user_id=$2 AND id=$3", data, x.owner, op.OperationIDs[0])
	precise := x.saveBike(x.mounting(id, x.day(10), workshopMountingInput{Start: x.day(8), GearID: x.bike, BikePosition: workshop.BikeRight, PositionReason: "precision"}))
	m.BikePosition, m.PositionReason = workshop.BikeRight, "precision"
	change := workshopMoves(x.day(4), id, m)
	change.Supersedes = precise.OperationIDs[0]
	if p := x.preview(x.request(change)); !slices.Contains(workshopIssueCodes(p.blocking()), "bikePlace") {
		t.Fatalf("allowed correction onto previous installation %+v", p.Issues)
	}
	change.At = x.day(9)
	x.saveBike(x.request(change))
}

func TestWorkshopBikeMergeNamesDisplacedShifter(t *testing.T) {
	x := newWorkshopSwapTest(t)
	other := x.commit(x.create("gear", "secondBike", `{"name":"Spare","typeKey":"bike.road","templateKey":"bike"}`)).References["secondBike"].ID
	a, b := x.part("bike.trigger", "One"), x.part("bike.shift_lever", "Two")
	x.commit(workshopMoves(x.day(2), a, workshop.Move{PartID: a, GearID: x.bike, Slot: workshop.BikeRight}))
	x.commit(workshopMoves(x.day(5), b, workshop.Move{PartID: b, GearID: other, Slot: workshop.BikeRight}))
	p := x.preview(x.merge(WorkshopRef{Kind: "gear", ID: other}, x.bike, nil))
	for _, i := range p.blocking() {
		if i.Code == "bikeConflict" && i.Target.ID == a && i.Parameters["other"] == b && i.Parameters["start"] == x.day(5) {
			return
		}
	}
	t.Fatalf("missing overlap: %+v", p.Issues)
}

func TestWorkshopBikeRestoreRejectsDuplicateSide(t *testing.T) {
	x := newWorkshopSwapTest(t)
	ctx := t.Context()
	bar, a, b := x.part("bike.handlebar", "Bar"), x.part("bike.trigger", "One"), x.part("bike.shift_lever", "Two")
	x.commit(workshopMoves(x.day(2), bar,
		workshop.Move{PartID: bar, GearID: x.bike, Slot: "handlebar"},
		workshop.Move{PartID: a, GearID: x.bike, Slot: workshop.BikeRight},
		workshop.Move{PartID: b, ParentID: bar, Slot: workshop.BikeLeft}))
	history, err := loadWorkshopOperations(ctx, x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	last := &history[len(history)-1]
	e, err := workshop.DecodeEffects(*last)
	if err != nil {
		t.Fatal(err)
	}
	for j, m := range e.Moves {
		if m.PartID == b {
			e.Moves[j].Slot, e.Moves[j].BikePosition = workshop.BikeRight, workshop.BikeRight
		}
	}
	last.Data, err = json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	projection, err := workshop.Replay(history)
	if err != nil || projection.Assembly.Blocked() {
		t.Fatalf("expected valid local places: %v", err)
	}
	counts := map[string]int{}
	for _, op := range history {
		counts[op.RequestID]++
	}
	var receipts []WorkshopReceipt
	for id, n := range counts {
		receipts = append(receipts, WorkshopReceipt{ID: id, RecordedAt: x.day(10), Count: n})
	}
	target := insertTestUser(t, x.db)
	tx, err := x.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := LockWorkshopRestoreTx(ctx, tx, target); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreWorkshopJournal(ctx, tx, target, receipts, history); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("expected conflicting positions: %v", err)
	}
	if got, err := loadWorkshopOperations(ctx, tx, target); err != nil || len(got) != 0 {
		t.Fatalf("partial restore: %d operations, %v", len(got), err)
	}
}
