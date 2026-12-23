package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (x workshopSwapTest) create(kind, ref, identity string) WorkshopChange {
	return WorkshopChange{Kind: "create", At: x.start, Target: WorkshopRef{Kind: kind, LocalRef: ref}, Data: json.RawMessage(`{"identity":` + identity + `}`)}
}

func (x workshopSwapTest) retype(target WorkshopRef, at time.Time, key string) WorkshopRequest {
	return x.request(WorkshopChange{Kind: "retype", At: at, Target: target, Data: json.RawMessage(`{"typeKey":"` + key + `"}`)})
}

// misplaced returns the severity with which a preview reports that a part does
// not belong where it is mounted, or nothing.
func (x workshopSwapTest) misplaced(r WorkshopRequest, part string) string {
	x.t.Helper()
	severity := ""
	for _, issue := range x.preview(r).Issues {
		if issue.Code == "incompatibleType" && issue.Target.ID == part && issue.Scope == WorkshopIssueChange {
			severity = issue.Severity
		}
	}
	return severity
}

// Every way to record a mounting reports a part that does not belong on its
// parent, and a part that is there already can be moved back.
func TestWorkshopMountingOnForeignPart(t *testing.T) {
	for name, templateKey := range map[string]string{"plain wheel": "", "wheel with a layout": "bike.wheel"} {
		t.Run(name, func(t *testing.T) {
			x := newWorkshopSwapTest(t)
			wheel := x.commit(x.create("part", "wheel", `{"typeKey":"bike.wheel","templateKey":"`+templateKey+`","name":"Wheel"}`)).References["wheel"].ID
			onBike := workshop.Move{PartID: wheel, GearID: x.bike, Slot: "wheel_front"}
			onChain := workshop.Move{PartID: wheel, ParentID: x.second}
			if got := x.misplaced(x.request(workshopMoves(x.day(12), wheel, onChain)), wheel); got != WorkshopWarning {
				t.Errorf("new mounting: %q", got)
			}
			entry := x.commit(workshopMoves(x.day(12), wheel, onBike)).OperationIDs[0]
			corrected := workshopMoves(x.day(12), wheel, onChain)
			corrected.Supersedes = entry
			if got := x.misplaced(x.request(corrected), wheel); got != WorkshopWarning {
				t.Errorf("corrected entry: %q", got)
			}
			if got := x.misplaced(x.mounting(wheel, x.day(12), workshopMountingInput{Start: x.day(12), ParentID: x.second}), wheel); got != WorkshopWarning {
				t.Errorf("corrected mounting: %q", got)
			}
			// What is wrong already is no finding of another date.
			entry = x.commit(corrected).OperationIDs[0]
			moved := workshopMoves(x.day(14), wheel, onChain)
			moved.Supersedes = entry
			if got := x.misplaced(x.request(moved), wheel); got != "" {
				t.Errorf("corrected time: %q", got)
			}
			back := workshopMoves(x.day(12), wheel, onBike)
			back.Supersedes = entry
			for how, r := range map[string]WorkshopRequest{
				"corrected entry":    x.request(back),
				"corrected mounting": x.mounting(wheel, x.day(12), workshopMountingInput{Start: x.day(12), GearID: x.bike, Slot: "wheel_front"}),
				"later move":         x.request(workshopMoves(x.day(25), wheel, onBike)),
			} {
				if blocking := x.preview(r).blocking(); len(blocking) != 0 || x.misplaced(r, wheel) != "" {
					t.Errorf("moved back by %s: %+v", how, blocking)
				}
			}
			x.commit(back)
			if got := x.mounts()[wheel]; len(got) != 1 || !got[0][0].Equal(x.day(12)) {
				t.Errorf("moved back: %v", got)
			}
		})
	}
}

// Another layout or type of an item asks the same of the parts mounted.
func TestWorkshopTypeCorrectionChecksMountings(t *testing.T) {
	x := newWorkshopSwapTest(t)
	made := x.commit(x.request(
		x.create("gear", "plain", `{"typeKey":"bike.road","name":"Plain"}`),
		x.create("part", "laid", `{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Laid out"}`),
		x.create("part", "wheel", `{"typeKey":"bike.wheel","name":"Wheel"}`),
		x.create("part", "tire", `{"typeKey":"bike.tire","name":"Tire"}`),
		x.create("part", "pedals", `{"typeKey":"bike.pedals","name":"Pedals"}`),
	).Changes...).References
	laid, wheel, tire, pedals := made["laid"].ID, made["wheel"].ID, made["tire"].ID, made["pedals"].ID
	// An assembly with a layout refuses what the catalog places elsewhere.
	if got := x.misplaced(x.request(workshopMoves(x.day(12), pedals, workshop.Move{PartID: pedals, ParentID: laid})), pedals); got != WorkshopBlocking {
		t.Errorf("part on an assembly with a layout: %q", got)
	}
	x.commit(workshopMoves(x.day(12), tire, workshop.Move{PartID: tire, ParentID: wheel}))
	x.commit(workshopMoves(x.day(12), pedals, workshop.Move{PartID: pedals, GearID: made["plain"].ID, Slot: "pedals"}))
	if got := x.misplaced(x.retype(workshopPartRef(wheel), x.start, "bike.chain"), tire); got != WorkshopWarning {
		t.Errorf("other type of the parent: %q", got)
	}
	if got := x.misplaced(x.retype(workshopPartRef(pedals), x.day(15), "bike.saddle"), pedals); got != WorkshopBlocking {
		t.Errorf("other type at a known position: %q", got)
	}
}
