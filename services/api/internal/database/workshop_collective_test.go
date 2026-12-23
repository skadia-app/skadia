package database

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A correction can take any part out of an entry that mounted several. The
// others keep their mountings, and the part is where it was without the entry.
func TestWorkshopCorrectionTakesPartOutOfEntry(t *testing.T) {
	x := newWorkshopSwapTest(t)
	made := x.commit(x.request(
		x.create("part", "bar", `{"typeKey":"bike.handlebar","name":"Handlebar"}`),
		x.create("part", "pedals", `{"typeKey":"bike.pedals","name":"Pedals"}`),
		x.create("part", "saddle", `{"typeKey":"bike.saddle","name":"Saddle"}`),
	).Changes...).References
	bar, pedals, saddle := made["bar"].ID, made["pedals"].ID, made["saddle"].ID
	on := func(part, slot string) workshop.Move { return workshop.Move{PartID: part, GearID: x.bike, Slot: slot} }
	all := []workshop.Move{on(bar, "handlebar"), on(pedals, "pedals"), on(saddle, "saddle")}
	entry := x.commit(workshopMoves(x.day(5), bar, all...)).OperationIDs[0]
	// Every part leaves again later: together, and one on its own.
	x.commit(workshopMoves(x.day(15), pedals, workshop.Move{PartID: pedals}))
	x.commit(workshopMoves(x.day(25), bar, workshop.Move{PartID: bar}, workshop.Move{PartID: saddle}))
	recorded := x.mounts()

	for _, out := range []string{saddle, pedals, bar} {
		c := workshopMoves(x.day(5), bar, slices.DeleteFunc(slices.Clone(all), func(m workshop.Move) bool { return m.PartID == out })...)
		c.Supersedes = entry
		r := x.request(c)
		p := x.preview(r)
		if len(p.blocking()) != 0 {
			t.Fatalf("blocked: %+v", p.blocking())
		}
		r.Digest = p.Digest
		result, err := x.db.CommitWorkshop(t.Context(), x.owner, r)
		if err != nil {
			t.Fatal(err)
		}
		mounts := x.mounts()
		for _, part := range []string{bar, pedals, saddle} {
			want := recorded[part]
			if part == out {
				want = nil
			}
			if !slices.EqualFunc(mounts[part], want, func(a, b [2]time.Time) bool { return a[0].Equal(b[0]) && a[1].Equal(b[1]) }) {
				t.Errorf("without %s: %s mounted %v, not %v", out, part, mounts[part], want)
			}
		}
		// The next correction of the entry puts the part back.
		s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(s.history, func(op workshop.Operation) bool { return op.ID == result.OperationIDs[0] })
		c = workshopMoves(x.day(5), s.history[i].Target.ID, all...)
		c.Supersedes = s.history[i].ID
		entry = x.commit(c).OperationIDs[0]
		if got := x.mounts(); len(got[out]) != 1 || !got[out][0][0].Equal(x.day(5)) {
			t.Errorf("%s back: %v", out, got[out])
		}
	}
}

// Work recorded on a part that an entry installed is asked about when the
// part leaves the entry, as when the entry is cancelled.
func TestWorkshopPartOutOfSwapAsksAboutLaterWork(t *testing.T) {
	x := newWorkshopSwapTest(t)
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	swap := s.history[slices.IndexFunc(s.history, func(op workshop.Operation) bool { return op.Kind == "move" && op.At.Equal(x.day(20)) })]
	service := x.commit(WorkshopChange{Kind: "service", At: x.day(25), Target: workshopPartRef(x.second),
		Data: json.RawMessage(`{"service":{"event":{"description":"Cleaned"}}}`)}).OperationIDs[0]

	cancel := x.preview(x.request(WorkshopChange{Kind: "cancel", At: time.Now().UTC(), Target: workshopPartRef(swap.Target.ID), Supersedes: swap.ID, Data: json.RawMessage(`{}`)}))
	// Only the first chain leaves; the second was never put on.
	c := workshopMoves(x.day(20), x.second, workshop.Move{PartID: x.first})
	c.Supersedes = swap.ID
	r := x.request(c)
	p := x.preview(r)
	key := "replacement:" + swap.ID + ":" + service
	for name, preview := range map[string]WorkshopPreview{"cancelled": cancel, "taken out": p} {
		if blocking := preview.blocking(); len(blocking) != 1 || blocking[0].Key != key || blocking[0].Code != "replacement_follower" {
			t.Errorf("%s: %+v", name, blocking)
		}
	}
	r.Decisions = map[string]string{key: "retain"}
	if blocking := x.preview(r).blocking(); len(blocking) != 0 {
		t.Errorf("confirmed: %+v", blocking)
	}
	// A correction that keeps the part asks nothing.
	c = workshopMoves(x.day(21), x.second, workshop.Move{PartID: x.first}, workshop.Move{PartID: x.second, GearID: x.bike, Slot: "chain"})
	c.Supersedes = swap.ID
	if blocking := x.preview(x.request(c)).blocking(); len(blocking) != 0 {
		t.Errorf("other time: %+v", blocking)
	}
}
