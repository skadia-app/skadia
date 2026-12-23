package database

import (
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// entry returns the ID of the latest operation of a part at an instant.
func (x workshopSwapTest) entry(part string, at time.Time) string {
	x.t.Helper()
	var id string
	if err := x.db.Pool.QueryRow(x.t.Context(), `SELECT id FROM workshop_operations WHERE user_id=$1 AND target_id=$2 AND effective_at=$3 AND kind='move'
 ORDER BY sequence DESC LIMIT 1`, x.owner, part, at).Scan(&id); err != nil {
		x.t.Fatal(err)
	}
	return id
}

func (x workshopSwapTest) part(typeKey, name string) string {
	x.t.Helper()
	return x.commit(x.create("part", "part", `{"typeKey":"`+typeKey+`","name":"`+name+`"}`)).References["part"].ID
}

// Whoever puts a part to a place that another one holds has to name that one,
// with a new entry as with a correction. The refusal names what brought it
// there, in the preview and when the request is sent without one.
func TestWorkshopOccupiedPlaceNeedsAnAnswer(t *testing.T) {
	x := newWorkshopSwapTest(t)
	third := x.part("bike.chain", "Third chain")
	mount := workshopMoves(x.day(25), third, workshop.Move{PartID: third, GearID: x.bike, Slot: "chain"})
	refused := func(change WorkshopChange) {
		t.Helper()
		r := x.request(change)
		if details := x.refusedHistory(r); details["partId"] != x.second || details["operationId"] != x.entry(x.second, x.day(20)) {
			t.Errorf("details %+v", details)
		}
		r.Digest = "unknown"
		_, err := x.db.CommitWorkshop(t.Context(), x.owner, r)
		if condition, _ := WorkshopViolation(err); !errors.Is(err, ErrWorkshopInvalid) || condition != WorkshopInvalidHistory {
			t.Errorf("commit: %v", err)
		}
	}
	refused(mount)
	stored := x.commit(x.create("gear", "spare", `{"typeKey":"bike.road","templateKey":"bike","name":"Spare bike"}`)).References["spare"].ID
	x.commit(workshopMoves(x.day(25), third, workshop.Move{PartID: third, GearID: stored, Slot: "chain"}))
	mount.Supersedes = x.entry(third, x.day(25))
	refused(mount)
}

// Whoever states a mounting with its period is asked about the parts it meets
// at that place. One that it takes off elsewhere needs an answer as well: the
// tire on the bike, where the wheel brings the new one.
func TestWorkshopStatedMountingTakesNoPlaceUnasked(t *testing.T) {
	x := newWorkshopSwapTest(t)
	wheel, direct, tire := x.part("bike.wheel", "Wheel"), x.part("bike.tire", "Tire on the bike"), x.part("bike.tire", "Tire")
	x.commit(workshopMoves(x.day(1), wheel, workshop.Move{PartID: wheel, GearID: x.bike, Slot: "wheel_front"}))
	x.commit(workshopMoves(x.day(2), direct, workshop.Move{PartID: direct, GearID: x.bike, Slot: "tire_front"}))
	before := x.mounts()
	for name, r := range map[string]WorkshopRequest{
		"move":     x.request(workshopMoves(x.day(10), tire, workshop.Move{PartID: tire, ParentID: wheel, Slot: "tire"})),
		"mounting": x.mounting(tire, x.day(10), workshopMountingInput{ParentID: wheel, Slot: "tire", Until: x.day(14)}),
	} {
		if details := x.refusedHistory(r); details["partId"] != direct || details["operationId"] != x.entry(direct, x.day(2)) {
			t.Errorf("%s: details %+v", name, details)
		}
	}
	x.want(before)
	// The place is free from day 6 on, so the mounting is taken as stated.
	x.commit(workshopMoves(x.day(6), direct, workshop.Move{PartID: direct}))
	r := x.mounting(tire, x.day(10), workshopMountingInput{ParentID: wheel, Slot: "tire", Until: x.day(14)})
	r.Digest = x.preview(r).Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
		t.Fatal(err)
	}
	if got := x.mounts()[tire]; len(got) != 1 || !got[0][0].Equal(x.day(10)) || !got[0][1].Equal(x.day(14)) {
		t.Errorf("mounted %v", got)
	}
}
