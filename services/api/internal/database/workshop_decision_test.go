package database

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Every open proposal says why it was not made on its own and what it would
// add. The reason follows today's evidence, and an activity that got its
// primary gear in the meantime asks nothing any more.
func TestWorkshopProposalReasons(t *testing.T) {
	x := newWorkshopSwapTest(t)
	other := x.commit(WorkshopChange{Kind: "create", At: x.day(20), Target: WorkshopRef{Kind: "gear", LocalRef: "other"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Other"}}`)}).References["other"].ID
	ride := func(n int, gears ...string) string {
		t.Helper()
		id := uuid.NewString()
		x.run(`INSERT INTO activities(id,user_id,sport_type,title,started_at,distance_m,moving_time_s) VALUES($1,$2,'cycling','Tour',$3,20000,3000)`, id, x.owner, x.day(n).Add(12*time.Hour))
		if _, err := x.db.OfferRecordedGear(t.Context(), x.owner, id, RecordedGear{Candidates: gears}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	both, unknown, clear, moved, settled := ride(12, x.bike, other), ride(14, other), ride(22, x.bike), ride(24, x.bike), ride(26, x.bike)
	x.run(`UPDATE activities SET started_at=started_at+interval '1 hour' WHERE id=$1`, moved)
	x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, x.owner, settled, other)
	reasons := func() map[string]string {
		t.Helper()
		v, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Section: "proposals"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range v.Proposals {
			out[r.ActivityID] = r.Reason
			parts := 0
			if r.GearID == x.bike {
				parts = 1
			}
			if r.Parts != parts || r.Usage[workshop.DistanceM] != 20000 || r.Usage[workshop.MovingTimeS] != 3000 {
				t.Errorf("%s: %+v", r.Reason, r)
			}
		}
		return out
	}
	want := map[string]string{both: ProposalAmbiguous, unknown: ProposalStatusUnknown, clear: ProposalUnconfirmed, moved: ProposalTimeChanged}
	if got := reasons(); !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// A status alone confirms nothing; it only changes the reason.
	x.commit(WorkshopChange{Kind: "status", At: x.day(0), Target: WorkshopRef{Kind: "gear", ID: other}, Data: json.RawMessage(`{"state":"stored"}`)})
	want[unknown] = ProposalInactive
	if got := reasons(); !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Decisions about several items in one request each reach their own activity.
func TestWorkshopDecisionsAcrossGear(t *testing.T) {
	x := newWorkshopSwapTest(t)
	other := x.commit(
		WorkshopChange{Kind: "create", At: x.day(0), Target: WorkshopRef{Kind: "gear", LocalRef: "other"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Other"}}`)},
		WorkshopChange{Kind: "status", At: x.day(0), Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "other"}, Data: json.RawMessage(`{"state":"active"}`)},
	).References["other"].ID
	want := map[string]string{}
	var changes []WorkshopChange
	for i, c := range []struct{ gear, decision string }{{x.bike, "approve"}, {other, "approve"}, {x.bike, "reject"}, {other, "approve"}, {other, "reject"}} {
		id := uuid.NewString()
		x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m) VALUES($1,$2,'cycling',$3,20000)`, id, x.owner, x.day(2*i+2))
		if _, err := x.db.OfferRecordedGear(t.Context(), x.owner, id, RecordedGear{Candidates: []string{x.bike, other}}); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(map[string]any{"review": map[string]string{"activityId": id, "decision": c.decision}})
		changes = append(changes, WorkshopChange{Kind: "assignmentReview", At: x.day(39), Order: int64(i), Target: WorkshopRef{Kind: "gear", ID: c.gear}, Data: data})
		if c.decision == "approve" {
			// The other item stays proposed next to the confirmed one.
			want[id] = c.gear + " " + map[string]string{x.bike: other, other: x.bike}[c.gear]
		} else if c.gear == other {
			want[id] = " " + x.bike
		} else {
			want[id] = " " + other
		}
	}
	x.commit(changes...)
	for id, state := range want {
		var got string
		if err := x.db.Pool.QueryRow(t.Context(), `SELECT coalesce((SELECT gear_id::text FROM activity_gear_assignments WHERE activity_id=$1 AND role_key='primary' AND source='user'),'')
 ||' '||coalesce((SELECT string_agg(gear_id::text,',') FROM workshop_assignment_reviews WHERE activity_id=$1),'')`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != state {
			t.Errorf("gear and open proposals %q, want %q", got, state)
		}
	}
}
