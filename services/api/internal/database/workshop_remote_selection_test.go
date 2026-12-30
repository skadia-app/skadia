package database

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopRemoteSelection(t *testing.T) {
	x := newWorkshopSwapTest(t)
	part := x.part("bike.handlebar_remote", "Remote")
	left := workshop.Move{PartID: part, GearID: x.bike, Slot: workshop.BikeRemoteLeft, RemoteFunctions: []any{"fork", "shock"}}
	x.commit(workshopMoves(x.day(2), part, left))
	x.commit(workshopMoves(x.day(8), part, workshop.Move{PartID: part}))
	// An omitted selection takes the previous value. A later correction to
	// that first visit must not reach across the second installation.
	left.RemoteFunctions = nil
	x.commit(workshopMoves(x.day(12), part, left))
	x.commit(WorkshopChange{Kind: "edit", Target: workshopPartRef(part), At: x.day(5),
		Data: json.RawMessage(`{"identity":{"typeKey":"bike.handlebar_remote","name":"Remote","attributes":{"bike.remote_functions":["fork"]}}}`)})
	check := func(day int, want ...any) {
		t.Helper()
		v, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Part: part, AsOf: x.day(day).Format(time.RFC3339)})
		if err != nil || v.Part == nil || v.Part.Identity == nil {
			t.Fatalf("day %d: %v", day, err)
		}
		if got := v.Part.Identity.RemoteSelection(); !slices.Equal(got, want) {
			t.Fatalf("day %d: functions %v, want %v", day, got, want)
		}
	}
	check(3, "fork", "shock")
	check(5, "fork")
	check(12, "fork", "shock")
	x.saveBike(x.mounting(part, x.day(14), workshopMountingInput{
		Start: x.day(12), GearID: x.bike, Slot: workshop.BikeRemoteLeft, BikePosition: workshop.BikeRemoteLeft,
	}))
	check(13, "fork")
	check(14, "fork", "shock")
	if got := x.bikeRow(part); !got.At.Since.Equal(x.day(14)) {
		t.Fatalf("retimed installation: %+v", got.At)
	}
	left.Slot, left.RemoteFunctions = workshop.BikeRemoteRight, []any{}
	saved := x.commit(workshopMoves(x.day(16), part, left))
	check(16)
	x.commit(WorkshopChange{Kind: "cancel", At: time.Now().UTC(), Target: workshopPartRef(part), Data: json.RawMessage(`{}`), Supersedes: saved.OperationIDs[0]})
	check(16, "fork", "shock")
}

func TestWorkshopRemoteSelectionAtSameInstant(t *testing.T) {
	x := newWorkshopSwapTest(t)
	part := x.part("bike.handlebar_remote", "Remote")
	move := workshop.Move{PartID: part, GearID: x.bike, Slot: workshop.BikeRemoteLeft}
	saved := x.commit(workshopMoves(x.day(2), part, move),
		WorkshopChange{Order: 2, Kind: "edit", Target: workshopPartRef(part), At: x.day(2),
			Data: json.RawMessage(`{"identity":{"typeKey":"bike.handlebar_remote","name":"Remote","attributes":{"bike.remote_functions":["fork"]}}}`)})
	x.commit(WorkshopChange{Kind: "cancel", At: time.Now().UTC(), Target: workshopPartRef(part), Data: json.RawMessage(`{}`), Supersedes: saved.OperationIDs[1]})
	if got := x.bikeRow(part).Identity.RemoteSelection(); len(got) != 0 {
		t.Fatalf("earlier mount copied a later edit at the same instant: %v", got)
	}
}

func TestWorkshopRemoteRenamedAfterEdit(t *testing.T) {
	x := newWorkshopSwapTest(t)
	part := x.part("bike.handlebar_remote", "Remote")
	x.commit(workshopMoves(x.day(2), part, workshop.Move{PartID: part, GearID: x.bike, Slot: workshop.BikeRemoteLeft, RemoteFunctions: []any{"fork"}}))
	edit := func(day int, name, selection string) WorkshopChange {
		return WorkshopChange{Kind: "edit", Target: workshopPartRef(part), At: x.day(day),
			Data: json.RawMessage(`{"identity":{"typeKey":"bike.handlebar_remote","name":"` + name + `","attributes":{"bike.remote_functions":["` + selection + `"]}}}`)}
	}
	first := x.commit(edit(5, "Remote", "shock"))
	rename := x.commit(edit(8, "Renamed", "shock"))
	fix := edit(5, "Remote", "seatpost")
	fix.Supersedes = first.OperationIDs[0]
	x.commit(fix)
	if got := x.bikeRow(part).Identity; got.Name != "Renamed" || !slices.Equal(got.RemoteSelection(), []any{"seatpost"}) {
		t.Fatalf("rename overrode correction: %s %v", got.Name, got.RemoteSelection())
	}
	v, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Part: part, Section: "operations"})
	if err != nil {
		t.Fatal(err)
	}
	id := rename.OperationIDs[0]
	for _, op := range v.Operations {
		if op.ID != id {
			continue
		}
		var effective, recorded workshop.Effects
		if json.Unmarshal(op.EditData, &effective) != nil || json.Unmarshal(op.Data, &recorded) != nil ||
			!slices.Equal(effective.Identity.RemoteSelection(), v.PriorIdentities[id].RemoteSelection()) ||
			!slices.Equal(recorded.Identity.RemoteSelection(), []any{"shock"}) {
			t.Fatal("rename history confused effective and recorded functions")
		}
		return
	}
	t.Fatal("missing rename")
}

func TestWorkshopRemoteResumedAfterTemporaryMount(t *testing.T) {
	x := newWorkshopSwapTest(t)
	part := x.part("bike.handlebar_remote", "Remote")
	x.commit(workshopMoves(x.day(2), part, workshop.Move{PartID: part, GearID: x.bike, Slot: workshop.BikeRemoteLeft, RemoteFunctions: []any{"fork"}}))
	x.commit(WorkshopChange{Kind: "edit", Target: workshopPartRef(part), At: x.day(5), Data: json.RawMessage(`{"identity":{"typeKey":"bike.handlebar_remote","name":"Remote","attributes":{"bike.remote_functions":[]}}}`)})
	r := x.mounting(part, x.day(8), workshopMountingInput{GearID: x.bike, Slot: workshop.BikeRemoteRight, BikePosition: workshop.BikeRemoteRight, Until: x.day(12)})
	r.Decisions = map[string]string{}
	for _, issue := range workshopBlockers(x.preview(r)) {
		if issue.Code != workshop.MountingOverlap {
			t.Fatalf("unexpected blocker %s", issue.Code)
		}
		r.Decisions[issue.Key] = "confirm"
	}
	x.saveBike(r)
	if got := x.bikeRow(part); got.At.BikePosition != workshop.BikeRemoteLeft || len(got.Identity.RemoteSelection()) != 0 {
		t.Fatalf("resumed with %s %v", got.At.BikePosition, got.Identity.RemoteSelection())
	}
}

func TestWorkshopRemoteCorrectAndMoveTogether(t *testing.T) {
	x := newWorkshopSwapTest(t)
	part := x.part("bike.handlebar_remote", "Remote")
	m := workshop.Move{PartID: part, GearID: x.bike, Slot: workshop.BikeRemoteLeft, RemoteFunctions: []any{"fork"}}
	old := x.commit(workshopMoves(x.day(2), part, m))
	m.RemoteFunctions = nil
	correction := workshopMoves(x.day(3), part, m)
	correction.Supersedes = old.OperationIDs[0]
	m.Slot = workshop.BikeRemoteRight
	next := workshopMoves(x.day(6), part, m)
	next.Order = 1
	x.commit(correction, next)
	if got := x.bikeRow(part).Identity.RemoteSelection(); !slices.Equal(got, []any{"fork"}) {
		t.Fatalf("second move missed corrected selection: %v", got)
	}
}
