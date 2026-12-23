package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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

// Correcting or cancelling an entry can end the mounting of a part it does not
// name at another time. That is saved, and the preview shows it.
func TestWorkshopCorrectionShiftsWhoYields(t *testing.T) {
	open := time.Time{}
	chain := func(x workshopSwapTest, part string) workshop.Move {
		return workshop.Move{PartID: part, GearID: x.bike, Slot: "chain"}
	}
	correct := func(at time.Time, entry, part string, moves ...workshop.Move) WorkshopChange {
		c := workshopMoves(at, part, moves...)
		c.Supersedes = entry
		return c
	}
	// The mounting of a part that the preview gives up and the one it plans.
	shows := func(x workshopSwapTest, p WorkshopPreview, part string, from, until, now time.Time) {
		x.t.Helper()
		has := func(spans []workshop.DirectSpan, end time.Time) bool {
			return slices.ContainsFunc(spans, func(s workshop.DirectSpan) bool {
				return s.PartID == part && s.Start.Equal(from) && s.End.Equal(end)
			})
		}
		if !has(p.MountImpact.Before.Direct, until) || !has(p.MountImpact.After.Direct, now) {
			x.t.Errorf("the preview leaves out %s: %+v", part, p.MountImpact)
		}
	}
	// The parts that the entry does not name, with the end their mounting gets.
	notices := func(x workshopSwapTest, p WorkshopPreview, want map[string]time.Time) {
		x.t.Helper()
		got := map[string]time.Time{}
		for _, issue := range p.Issues {
			if issue.Code != workshop.MountingChanges {
				continue
			}
			until, err := time.Parse(time.RFC3339Nano, fmt.Sprint(issue.Parameters["until"]))
			if err != nil || issue.Severity != WorkshopWarning || issue.Parameters["gearId"] != x.bike || p.Names[issue.Target.ID].Name == "" {
				x.t.Errorf("notice %+v", issue)
			}
			got[issue.Target.ID] = until
		}
		if !maps.EqualFunc(got, want, time.Time.Equal) {
			x.t.Errorf("notices %v, want %v", got, want)
		}
	}
	save := func(x workshopSwapTest, change WorkshopChange) WorkshopPreview {
		x.t.Helper()
		r := x.request(change)
		p := x.preview(r)
		r.Digest = p.Digest
		if _, err := x.db.CommitWorkshop(x.t.Context(), x.owner, r); err != nil {
			x.t.Fatalf("%v %+v", err, p.Issues)
		}
		return p
	}

	t.Run("swap between two others cancelled", func(t *testing.T) {
		x := newWorkshopSwapTest(t)
		third := x.part("bike.chain", "Third chain")
		x.commit(workshopMoves(x.day(30), third, workshop.Move{PartID: x.second}, chain(x, third)))
		p := save(x, WorkshopChange{Kind: "cancel", At: time.Now().UTC().Truncate(time.Microsecond), Target: workshopPartRef(x.second), Data: json.RawMessage(`{}`), Supersedes: x.entry(x.second, x.day(20))})
		shows(x, p, x.first, x.day(10), x.day(20), x.day(30))
		x.want(map[string][][2]time.Time{x.first: {{x.day(10), x.day(30)}}, third: {{x.day(30), open}}})
	})
	t.Run("swap moved behind the next one", func(t *testing.T) {
		x := newWorkshopSwapTest(t)
		third := x.part("bike.chain", "Third chain")
		x.commit(workshopMoves(x.day(30), third, workshop.Move{PartID: x.second}, chain(x, third)))
		entry := x.entry(x.second, x.day(20))
		// The first chain has left by then, so taking it off means nothing.
		p := x.preview(x.request(correct(x.day(32), entry, x.second, workshop.Move{PartID: x.first}, chain(x, x.second))))
		if issues := workshopBlockers(p); len(issues) != 1 || issues[0].Code != WorkshopIssueNotMounted || issues[0].Target.ID != x.first {
			t.Fatalf("issues %+v", issues)
		}
		p = save(x, correct(x.day(32), entry, x.second, chain(x, x.second)))
		shows(x, p, third, x.day(30), open, x.day(32))
		notices(x, p, map[string]time.Time{x.first: x.day(30), third: x.day(32)})
		x.want(map[string][][2]time.Time{x.first: {{x.day(10), x.day(30)}}, third: {{x.day(30), x.day(32)}}, x.second: {{x.day(32), open}}})
	})
	t.Run("entry moved that an earlier part ends at", func(t *testing.T) {
		x := newWorkshopSwapTest(t)
		late := x.part("bike.chain", "Late chain")
		x.commit(workshopMoves(x.day(5), late, chain(x, late)))
		for _, day := range []int{12, 8} {
			until := x.mounts()[late][0][1]
			p := save(x, correct(x.day(day), x.entry(x.first, until), x.first, chain(x, x.first)))
			shows(x, p, late, x.day(5), until, x.day(day))
			notices(x, p, map[string]time.Time{late: x.day(day)})
			x.want(map[string][][2]time.Time{late: {{x.day(5), x.day(day)}}, x.first: {{x.day(day), x.day(20)}}, x.second: {{x.day(20), open}}})
		}
	})
	t.Run("another part in the entry", func(t *testing.T) {
		x := newWorkshopSwapTest(t)
		late, other := x.part("bike.chain", "Late chain"), x.part("bike.chain", "Other chain")
		x.commit(workshopMoves(x.day(5), late, chain(x, late)))
		save(x, correct(x.day(10), x.entry(x.first, x.day(10)), x.first, chain(x, other)))
		x.want(map[string][][2]time.Time{late: {{x.day(5), x.day(10)}}, other: {{x.day(10), x.day(20)}}, x.second: {{x.day(20), open}}})
	})
	t.Run("saved again after a merge", func(t *testing.T) {
		x := newWorkshopSwapTest(t)
		made := x.commit(x.request(
			x.create("gear", "dup", `{"typeKey":"bike.road","templateKey":"bike","name":"Bike again"}`),
			x.create("part", "w1", `{"typeKey":"bike.wheel","name":"First wheel"}`),
			x.create("part", "w2", `{"typeKey":"bike.wheel","name":"Second wheel"}`),
		).Changes...).References
		dup, w1, w2 := made["dup"].ID, made["w1"].ID, made["w2"].ID
		front := func(part, bike string) workshop.Move {
			return workshop.Move{PartID: part, GearID: bike, Slot: "wheel_front"}
		}
		x.commit(workshopMoves(x.day(10), w1, front(w1, dup)))
		x.commit(workshopMoves(x.day(5), w2, front(w2, dup)))
		r := x.merge(WorkshopRef{Kind: "gear", ID: dup}, x.bike, nil)
		r.Digest = x.preview(r).Digest
		if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
			t.Fatal(err)
		}
		before := x.mounts()
		p := save(x, correct(x.day(10), x.entry(w1, x.day(10)), w1, front(w1, x.bike)))
		if len(p.MountImpact.Before.Direct)+len(p.MountImpact.After.Direct) != 0 {
			t.Errorf("changes %+v", p.MountImpact)
		}
		x.want(before)
	})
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
