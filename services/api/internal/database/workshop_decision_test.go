package database

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopReviewDecisions(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	view := func() WorkshopView {
		t.Helper()
		v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Section: "proposals", Gear: gear})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	send := func(save bool, changes ...WorkshopChange) WorkshopPreview {
		t.Helper()
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: view().Revision, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		if save {
			if _, err = db.CommitWorkshop(ctx, owner, r); err != nil {
				t.Fatalf("%v: %+v", err, preview.Issues)
			}
		} else if _, err = db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
			t.Fatalf("unproven status: %v", err)
		}
		return preview
	}
	send(true, WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	var ids []string
	for i := range 2 {
		id := uuid.NewString()
		ids = append(ids, id)
		if _, err := db.Pool.Exec(ctx, "INSERT INTO activities(id,user_id,sport_type,title,started_at,distance_m) VALUES($1,$2,'cycling','Tour',$3,1200)", id, owner, at.Add(-time.Hour-time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if block, err := db.PrepareRuleGearAssignment(ctx, id, owner, gear); err != nil || block != GearUnresolved {
			t.Fatalf("proposal: %q %v", block, err)
		}
	}
	v := view()
	if v.Counts.Proposals != 2 || len(v.Proposals) != 2 || v.Proposals[0].State != "unknown" || v.Gear.Lifetime[workshop.DistanceM].Value != 0 {
		t.Fatalf("initial proposals: %+v", v)
	}
	decision := func(i int, action string) WorkshopChange {
		data, _ := json.Marshal(map[string]any{"review": map[string]string{"activityId": ids[i], "decision": action}})
		return WorkshopChange{Kind: "assignmentReview", At: at, Order: int64(i + 1), Target: WorkshopRef{Kind: "gear", ID: gear}, Data: data}
	}
	if p := send(false, decision(0, "approve")); len(p.Issues) == 0 {
		t.Fatal("missing explanation")
	}
	p := send(true, WorkshopChange{Kind: "status", At: at.Add(-2 * time.Hour), Target: WorkshopRef{Kind: "gear", ID: gear}, Data: json.RawMessage(`{"state":"active"}`)}, decision(0, "approve"), decision(1, "reject"))
	v = view()
	if v.Counts.Proposals != 0 || len(p.Impact) != 1 || p.Impact[0].After[workshop.DistanceM].Value != 1200 || v.Gear.Lifetime[workshop.DistanceM].Value != 1200 {
		t.Fatalf("proposal impact %+v, totals %+v", p.Impact, v.Gear.Lifetime)
	}
	// Later imports neither assign nor propose what was rejected.
	if got, err := db.BackfillActivityGear(ctx, owner, ids[1], []string{gear}); err != nil || got != (model.GearOutcome{}) {
		t.Fatalf("import assigned rejected gear: %+v, %v", got, err)
	}
	if got, err := db.OfferRecordedGear(ctx, owner, ids[1], RecordedGear{Items: []string{gear}}); err != nil || got != (model.GearOutcome{}) {
		t.Fatalf("import proposed rejected gear: %+v, %v", got, err)
	}
}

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
