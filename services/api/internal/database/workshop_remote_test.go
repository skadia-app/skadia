package database

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopBikeRemoteTransferAndReplacement(t *testing.T) {
	x := newWorkshopSwapTest(t)
	bar, next := x.part("bike.handlebar", "Bar"), x.part("bike.handlebar", "Spare")
	first, second := x.part("bike.handlebar_remote", "One"), x.part("bike.handlebar_remote", "Two")
	direct, incoming := x.part("bike.handlebar_remote", "Three"), x.part("bike.handlebar_remote", "Four")
	shifter := x.part("bike.trigger", "Trigger")
	on := func(id, parent string) workshop.Move {
		return workshop.Move{PartID: id, ParentID: parent, Slot: workshop.BikeRemoteLeft}
	}
	x.commit(workshopMoves(x.day(2), bar,
		workshop.Move{PartID: bar, GearID: x.bike, Slot: "handlebar"},
		on(first, bar), on(second, bar), on(incoming, next),
		workshop.Move{PartID: direct, GearID: x.bike, Slot: workshop.BikeRemoteLeft},
		workshop.Move{PartID: shifter, GearID: x.bike, Slot: workshop.BikeLeft}))
	swap := x.request(workshopMoves(x.day(12), next, workshop.Move{PartID: bar}, workshop.Move{PartID: next, GearID: x.bike, Slot: "handlebar"}))
	x.bikeAnswer(&swap, "bikeHandlebar", first, "transfer")
	x.bikeAnswer(&swap, "bikeHandlebar", second, "transfer")
	x.bikeAnswer(&swap, "bikeDirect", direct, "transfer")
	x.bikeAnswer(&swap, "bikeDirect", shifter, "stay")
	saved := x.saveBike(swap)
	for _, id := range []string{first, second, direct} {
		row := x.bikeRow(id)
		if row.At.ParentID != next || row.At.BikePosition != workshop.BikeRemoteLeft || !row.At.DirectSince.Equal(x.day(12)) || !row.At.Since.Equal(x.day(2)) ||
			row.SinceMount[workshop.DistanceM].Value != 570000 || row.SinceDirect[workshop.DistanceM].Value != 420000 {
			t.Fatalf("transfer: %+v, %+v, %+v", row.At, row.SinceMount, row.SinceDirect)
		}
	}
	replacement := x.part("bike.handlebar_remote", "Replacement")
	replaced := x.commit(workshopMoves(x.day(16), replacement, workshop.Move{PartID: second}, on(replacement, next)))
	if row := x.bikeRow(second); row.At.ParentID != "" || row.At.GearID != "" || row.Lifetime[workshop.DistanceM].Value != 210000 {
		t.Fatalf("replaced part: %+v, %+v", row.At, row.Lifetime)
	}
	for id, from := range map[string]int{first: 2, direct: 2, incoming: 12, replacement: 16, shifter: 2} {
		if row := x.bikeRow(id); row.At.GearID != x.bike || !row.At.Since.Equal(x.day(from)) {
			t.Fatalf("unexpected displacement: %+v", row.At)
		}
	}
	v, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Section: "operations"})
	if err != nil {
		t.Fatal(err)
	}
	var transfers int
	for _, e := range v.Exchanges[saved.OperationIDs[0]] {
		if e.Position == workshop.BikeRemoteLeft {
			if e.MountedPartID != "" && e.RemovedPartID != "" {
				t.Fatalf("false replacement: %+v", e)
			}
			transfers++
		}
	}
	if got := v.Exchanges[replaced.OperationIDs[0]]; transfers != 7 || len(got) != 1 || got[0].RemovedPartID != second || got[0].MountedPartID != replacement {
		t.Fatalf("transfers %d, replacement %+v", transfers, got)
	}
}

func TestWorkshopBikeRemotePersonalSlots(t *testing.T) {
	x := newWorkshopSwapTest(t)
	x.commit(WorkshopChange{Kind: "catalog", At: x.start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"catalog":{"templates":[
		{"key":"personal.bar","labels":{"en":"Bar"},"componentType":"bike.handlebar","slots":[
			{"key":"handlebar_remote_left","componentType":"bike.handlebar_remote"},
			{"key":"shared","componentType":"bike.handlebar_remote","multiple":true}]}
	]}}`)})
	bar := x.commit(x.create("part", "bar", `{"typeKey":"bike.handlebar","name":"Bar","templateKey":"personal.bar"}`)).References["bar"].ID
	a, b, c := x.part("bike.handlebar_remote", "A"), x.part("bike.handlebar_remote", "B"), x.part("bike.handlebar_remote", "C")
	on := func(part, slot string) workshop.Move {
		return workshop.Move{PartID: part, ParentID: bar, Slot: slot, BikePosition: workshop.BikeRemoteRight}
	}
	unnamed := on(a, workshop.BikeRemoteLeft)
	unnamed.BikePosition = ""
	for _, invalid := range []workshop.Move{unnamed, on(a, workshop.BikeRemoteRight), {PartID: a, GearID: x.bike, Slot: workshop.BikeLeft}} {
		if p := x.preview(x.request(workshopMoves(x.day(2), a, invalid))); !slices.Contains(workshopIssueCodes(p.blocking()), "bikePlace") {
			t.Fatalf("invalid place accepted: %+v, %+v", invalid, p.Issues)
		}
	}
	x.commit(workshopMoves(x.day(3), a, on(a, workshop.BikeRemoteLeft), on(b, "shared"), on(c, "shared")))
	r := x.request(workshopMoves(x.day(6), c, on(c, workshop.BikeRemoteLeft)))
	x.bikeAnswer(&r, "bikeConflict", a, "store")
	x.saveBike(r)
	if x.bikeRow(a).At.ParentID != "" || x.bikeRow(b).At.Slot != "shared" || x.bikeRow(c).At.Slot != workshop.BikeRemoteLeft {
		t.Fatal("local clamp capacity ignored")
	}
	// The single clamp limits only the bar. Even a backdated direct
	// installation on the same side of the bike is still independent.
	x.commit(workshopMoves(x.day(8), bar, workshop.Move{PartID: bar, GearID: x.bike, Slot: "handlebar"}))
	x.saveBike(x.mounting(a, x.day(10), workshopMountingInput{GearID: x.bike, Slot: workshop.BikeRemoteRight, BikePosition: workshop.BikeRemoteRight}))
	for _, id := range []string{a, b, c} {
		if row := x.bikeRow(id); row.At.GearID != x.bike || row.At.Position != workshop.BikeRemoteRight {
			t.Fatalf("shared side: %+v", row.At)
		}
	}
}

func TestWorkshopBikeRemoteDatedFunctions(t *testing.T) {
	x := newWorkshopSwapTest(t)
	id := x.commit(x.create("part", "remote", `{"typeKey":"bike.handlebar_remote","name":"Remote","attributes":{"bike.remote_functions":["fork","shock"]}}`)).References["remote"].ID
	other := x.part("bike.handlebar_remote", "Second")
	mount := func(part string) workshop.Move {
		return workshop.Move{PartID: part, GearID: x.bike, Slot: workshop.BikeRemoteLeft}
	}
	x.commit(workshopMoves(x.day(2), id, mount(id), mount(other)))
	edit := func(day int, values string) WorkshopChange {
		return WorkshopChange{Kind: "edit", At: x.day(day), Target: workshopPartRef(id), Data: json.RawMessage(`{"identity":{"typeKey":"bike.handlebar_remote","name":"Remote","attributes":{"bike.remote_functions":` + values + `}}}`)}
	}
	check := func(day int, want []any) {
		t.Helper()
		v, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Part: id, AsOf: x.day(day).Format(time.DateOnly), Section: "intervals"})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(v.Part.Attributes["bike.remote_functions"], want) || len(v.Intervals) != 1 || !v.Part.At.Since.Equal(x.day(2)) || v.Part.Lifetime[workshop.DistanceM].Value != 570000 {
			t.Fatalf("day %d: %+v, %+v, %+v", day, v.Part.Attributes, v.Part.At, v.Part.Lifetime)
		}
	}
	x.commit(edit(21, `[]`))
	change := x.commit(edit(12, `["fork"]`))
	check(10, []any{"fork", "shock"})
	check(15, []any{"fork"})
	check(25, []any{})
	corrected := edit(14, `["seatpost","other"]`)
	corrected.Supersedes = change.OperationIDs[0]
	fixed := x.commit(corrected)
	check(13, []any{"fork", "shock"})
	check(15, []any{"seatpost", "other"})
	x.commit(WorkshopChange{Kind: "cancel", At: x.day(26), Target: workshopPartRef(id), Data: json.RawMessage(`{}`), Supersedes: fixed.OperationIDs[0]})
	check(15, []any{"fork", "shock"})
	check(25, []any{})
	x.checkRemoteRestore(id, other)
	x.saveBike(x.mounting(other, x.day(4), workshopMountingInput{Start: x.day(2), GearID: x.bike, Slot: workshop.BikeRemoteLeft, BikePosition: workshop.BikeRemoteLeft}))
	if !x.bikeRow(other).At.Since.Equal(x.day(4)) || !x.bikeRow(id).At.Since.Equal(x.day(2)) {
		t.Fatal("correction affected neighbour")
	}
	x.commit(workshopMoves(x.day(28), id, workshop.Move{PartID: id, GearID: x.bike, Slot: workshop.BikeRemoteRight}))
	if row := x.bikeRow(id); !row.At.Since.Equal(x.day(28)) || row.SinceMount[workshop.DistanceM].Value != 180000 {
		t.Fatalf("side change: %+v, %+v", row.At, row.SinceMount)
	}
}

// Restore the synthetic journal into another account with remapped equipment,
// as the archive importer does. Neither account shares equipment IDs.
func (x workshopSwapTest) checkRemoteRestore(id, other string) {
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
		receipts = append(receipts, WorkshopReceipt{ID: key, RecordedAt: x.day(28), Count: n})
	}
	if err := insertWorkshopIdentities(ctx, tx, target, items); err != nil {
		t.Fatal(err)
	}
	if err := LockWorkshopRestoreTx(ctx, tx, target); err != nil {
		t.Fatal(err)
	}
	// Dropping the snapshot would allow an earlier correction to change this installation.
	incomplete := slices.Clone(history)
	for i, op := range incomplete {
		if op.Kind != "move" || !op.At.Equal(x.day(2)) {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			t.Fatal(err)
		}
		e.Moves[0].RemoteFunctions = nil
		incomplete[i].Data, err = json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	if _, err := RestoreWorkshopJournal(ctx, tx, target, receipts, incomplete); err == nil {
		t.Fatal("restored a remote without an installation snapshot")
	}
	if _, err := RestoreWorkshopJournal(ctx, tx, target, receipts, history); err != nil {
		t.Fatal(err)
	}
	s, err := loadWorkshopSnapshot(ctx, tx, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{id, other} {
		if at := s.projection.Lifecycle.At(workshopPart(ids[part]), x.day(25)); at.GearID != ids[x.bike] {
			t.Fatalf("restored attachment %+v", at)
		}
	}
	for day, want := range map[int][]any{15: {"fork", "shock"}, 25: {}} {
		i := s.projection.IdentityAt(workshopPart(ids[id]), x.day(day))
		if i == nil || !reflect.DeepEqual(i.Attributes["bike.remote_functions"], want) {
			t.Fatalf("restored day %d: %+v", day, i)
		}
	}
}

func TestWorkshopBikeRemoteTransferRespectsNamedClamp(t *testing.T) {
	x := newWorkshopSwapTest(t)
	old, next := x.part("bike.handlebar", "Old bar"), x.part("bike.handlebar", "New bar")
	remote, bell := x.part("bike.handlebar_remote", "Remote"), x.part("bike.bell", "Bell")
	x.commit(workshopMoves(x.day(2), old,
		workshop.Move{PartID: old, GearID: x.bike, Slot: "handlebar"},
		workshop.Move{PartID: remote, ParentID: old, Slot: workshop.BikeRemoteLeft},
		workshop.Move{PartID: bell, ParentID: next, Slot: workshop.BikeRemoteLeft}))
	r := x.request(workshopMoves(x.day(5), next, workshop.Move{PartID: old}, workshop.Move{PartID: next, GearID: x.bike, Slot: "handlebar"}))
	for _, issue := range x.preview(r).blocking() {
		if issue.Code == "bikeHandlebar" && issue.Target.ID == remote {
			if slices.Contains(issue.Choices, "transfer") || !slices.Contains(issue.Choices, "stay") {
				t.Fatalf("exclusive named clamp: %v", issue.Choices)
			}
			return
		}
	}
	t.Fatal("missing handlebar choices")
}
