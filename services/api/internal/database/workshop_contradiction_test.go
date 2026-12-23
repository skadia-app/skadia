package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (x workshopSwapTest) request(changes ...WorkshopChange) WorkshopRequest {
	x.t.Helper()
	for i := range changes {
		changes[i].Order = int64(i)
	}
	return WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: changes}
}

func workshopMoves(at time.Time, part string, moves ...workshop.Move) WorkshopChange {
	data, _ := json.Marshal(map[string]any{"moves": moves})
	return WorkshopChange{Kind: "move", At: at, Target: workshopPartRef(part), Data: data}
}

// refusedHistory previews a request that contradicts the history and returns
// what the refusal names.
func (x workshopSwapTest) refusedHistory(r WorkshopRequest) map[string]any {
	x.t.Helper()
	_, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r)
	if condition, _ := WorkshopViolation(err); !errors.Is(err, ErrWorkshopInvalid) || condition != WorkshopInvalidHistory {
		x.t.Fatalf("not refused for the history: %v", err)
	}
	return WorkshopViolationDetails(err)
}

// A wheel that moves to a bike without a layout, and without a position there,
// keeps nothing else from being recorded for an earlier time.
func TestWorkshopEarlierChangeAfterMoveWithoutPosition(t *testing.T) {
	x := newWorkshopSwapTest(t)
	made := x.commit(x.request(
		x.create("gear", "plain", `{"typeKey":"bike.road","name":"Plain"}`),
		x.create("part", "wheel", `{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}`),
		x.create("part", "tire", `{"typeKey":"bike.tire","name":"Tire"}`),
		x.create("part", "saddle", `{"typeKey":"bike.saddle","name":"Saddle"}`),
	).Changes...).References
	plain, wheel, tire, saddle := made["plain"].ID, made["wheel"].ID, made["tire"].ID, made["saddle"].ID
	x.commit(workshopMoves(x.day(12), wheel, workshop.Move{PartID: wheel, GearID: x.bike, Slot: "wheel_front"}, workshop.Move{PartID: tire, ParentID: wheel, Slot: "tire"}))
	x.commit(workshopMoves(x.day(30), wheel, workshop.Move{PartID: wheel, GearID: plain}))

	x.commit(workshopMoves(x.day(15), saddle, workshop.Move{PartID: saddle, GearID: x.bike, Slot: "saddle"}))
	want := x.mounts()[tire]
	if len(want) != 1 || !want[0][0].Equal(x.day(12)) || !want[0][1].IsZero() {
		t.Fatalf("tire %v", want)
	}
}

// A tire swap recorded late takes no distance from the wheel.
func TestWorkshopLateTireSwapKeepsWheelDistance(t *testing.T) {
	x := newWorkshopSwapTest(t)
	made := x.commit(x.request(
		x.create("part", "wheel", `{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}`),
		x.create("part", "first", `{"typeKey":"bike.tire","name":"First tire"}`),
		x.create("part", "second", `{"typeKey":"bike.tire","name":"Second tire"}`),
		x.create("part", "third", `{"typeKey":"bike.tire","name":"Third tire"}`),
	).Changes...).References
	wheel, first, second, third := made["wheel"].ID, made["first"].ID, made["second"].ID, made["third"].ID
	tire := func(part string) workshop.Move { return workshop.Move{PartID: part, ParentID: wheel, Slot: "tire"} }
	want := func(when string, distances map[string]float64) {
		t.Helper()
		s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
		if err != nil {
			t.Fatal(err)
		}
		usage, err := s.usage(s.projection)
		if err != nil {
			t.Fatal(err)
		}
		for part, distance := range distances {
			counters, err := usage.lifetime(s.projection, workshopPart(part))
			if err != nil {
				t.Fatal(err)
			}
			if got := counterTotals(counters).Distance; got != distance {
				t.Errorf("%s: %s has %.0f m, not %.0f", when, s.projection.Identities[workshopPart(part)].Name, got, distance)
			}
		}
	}
	x.commit(workshopMoves(x.day(25), third, tire(third)))
	x.commit(workshopMoves(x.day(10), first, tire(first)))
	x.commit(workshopMoves(x.day(12), wheel, workshop.Move{PartID: wheel, GearID: x.bike, Slot: "wheel_front"}))
	want("before", map[string]float64{wheel: 420000, first: 180000, third: 240000})
	x.commit(workshopMoves(x.day(18), second, workshop.Move{PartID: first}, tire(second)))
	want("after", map[string]float64{wheel: 420000, first: 90000, second: 90000, third: 240000})
}

// What a refused change contradicts is named, so the user can open the entry.
func TestWorkshopHistoryRefusalNamesEntry(t *testing.T) {
	x := newWorkshopSwapTest(t)
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	entry := func(at time.Time) string {
		for _, op := range s.history {
			if op.Kind == "move" && op.At.Equal(at) {
				return op.ID
			}
		}
		t.Fatalf("no entry at %s", at)
		return ""
	}
	details := x.refusedHistory(x.request(WorkshopChange{Kind: "status", At: x.day(5), Target: workshopPartRef(x.first), Data: json.RawMessage(`{"state":"retired"}`)}))
	names, _ := details["names"].(map[string]WorkshopName)
	if details["partId"] != x.first || details["operationId"] != entry(x.day(10)) || details["kind"] != "move" ||
		details["at"] != x.day(10).Format(time.RFC3339Nano) || names[x.first].Name != "First chain" {
		t.Errorf("retired before its mounting: %+v", details)
	}
	// The position is taken; the entry that filled it is named, not the new one.
	details = x.refusedHistory(x.request(workshopMoves(x.day(25), x.first, workshop.Move{PartID: x.first, GearID: x.bike, Slot: "chain"})))
	if details["partId"] != x.second || details["operationId"] != entry(x.day(20)) {
		t.Errorf("occupied position: %+v", details)
	}
	details = x.refusedHistory(x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(5), GearID: x.bike, Slot: "chain", Until: x.day(15)}))
	if details["partId"] != x.first || details["operationId"] != entry(x.day(10)) {
		t.Errorf("unknown mounting: %+v", details)
	}
}
