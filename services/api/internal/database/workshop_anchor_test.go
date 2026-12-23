package database

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopActivityAnchor(t *testing.T) {
	db := mapLayerTestDB(t)
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	activity := insertActivityForUsageTest(t, db, owner, gear, 1000, 120, 125, 5, 7)
	foreign := insertActivityForUsageTest(t, db, other, insertGearForUsageTest(t, db, other, "Tour"), 1000, 120, 125, 5, 7)
	ctx := t.Context()
	var start time.Time
	if err := db.Pool.QueryRow(ctx, `UPDATE activities SET ended_at=NULL WHERE id=$1 RETURNING started_at`, activity).Scan(&start); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	request := func(id, boundary string, when time.Time) WorkshopRequest {
		data, _ := json.Marshal(map[string]any{"state": "active", "anchor": map[string]string{"activityId": id, "boundary": boundary}})
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
			{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
			{Kind: "status", Order: 1, At: when, Target: WorkshopRef{Kind: "gear", ID: gear}, Data: data},
		}}
	}
	if _, err := db.PreviewWorkshop(ctx, owner, request(foreign, "start", start)); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("foreign activity: %v", err)
	}
	for _, req := range []WorkshopRequest{request(activity, "end", start), request(activity, "start", at), request(activity, "middle", start)} {
		if _, err := db.PreviewWorkshop(ctx, owner, req); !errors.Is(err, ErrWorkshopInvalid) {
			t.Fatalf("wrong boundary: %v", err)
		}
	}
	req := request(activity, "start", start)
	data, _ := json.Marshal(map[string]any{"identity": map[string]string{"name": "Spare", "typeKey": "bike.chain"}, "anchor": map[string]string{"activityId": activity, "boundary": "start"}})
	req.Changes = append(req.Changes, WorkshopChange{Kind: "create", Order: 2, At: start, Target: WorkshopRef{Kind: "part", LocalRef: "spare"}, Data: data})
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	// The history names the anchoring activity by its title, read like the titles of evidence rows.
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET title='Ridge loop',title_is_manual=true WHERE id=$1`, activity); err != nil {
		t.Fatal(err)
	}
	if v, err := db.WorkshopView(ctx, owner, WorkshopQuery{View: "history", Section: "operations"}); err != nil ||
		len(v.ActivityTitles) != 1 || v.ActivityTitles[activity] != "Ridge loop" {
		t.Fatalf("titles %+v %v", v.ActivityTitles, err)
	}
	if v, err := db.WorkshopView(ctx, other, WorkshopQuery{View: "history", Section: "operations"}); err != nil || len(v.ActivityTitles) != 0 {
		t.Fatalf("other owner titles %+v %v", v.ActivityTitles, err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET started_at=started_at-interval '2 min' WHERE id=$1`, activity); err != nil {
		t.Fatal(err)
	}
	snapshot, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	issues := map[string]bool{}
	for _, issue := range snapshot.anchorIssues {
		issues[issue.Key] = true
		if issue.Scope != WorkshopIssueExisting {
			t.Errorf("%s counts as raised by a change", issue.Key)
		}
	}
	if len(issues) != 2 || !issues["anchor:"+result.OperationIDs[1]] || !issues["anchor:"+result.OperationIDs[2]] ||
		!snapshot.projection.Operations[0].At.Equal(start) || snapshot.projection.Lifecycle.At(workshop.Target{Kind: "gear", ID: gear}, start.Add(-time.Minute)).Active {
		t.Fatalf("moving activity changed history or lost discrepancy: %+v", snapshot.anchorIssues)
	}
}

// The bookings say at which activity they were recorded, and whether it has been moved since.
func TestWorkshopCostAnchors(t *testing.T) {
	db := mapLayerTestDB(t)
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	activity := insertActivityForUsageTest(t, db, owner, gear, 1000, 120, 125, 5, 7)
	ctx := t.Context()
	var start time.Time
	if err := db.Pool.QueryRow(ctx, `SELECT started_at FROM activities WHERE id=$1`, activity).Scan(&start); err != nil {
		t.Fatal(err)
	}
	cost := func(anchor string) json.RawMessage {
		return json.RawMessage(`{` + anchor + `"cost":{"posting":{"kind":"purchase","state":"booked","amount":"30","currency":"EUR","payerGearId":"` + gear + `"}}}`)
	}
	target := WorkshopRef{Kind: "gear", ID: gear}
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC(), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "cost", Order: 1, At: start, Target: target, Data: cost(`"anchor":{"activityId":"` + activity + `","boundary":"start"},`)},
		{Kind: "cost", Order: 2, At: start, Target: target, Data: cost("")},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, drifted := range []bool{false, true} {
		v, err := db.WorkshopView(ctx, owner, WorkshopQuery{View: "costs"})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]WorkshopCostAnchor{result.OperationIDs[1]: {ActivityAnchor: workshop.ActivityAnchor{ActivityID: activity, Boundary: "start"}, Drifted: drifted}}
		if !maps.Equal(v.Costs.Anchors, want) {
			t.Fatalf("anchors %+v, want %+v", v.Costs.Anchors, want)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET started_at=started_at-interval '2 min' WHERE id=$1`, activity); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkshopReferencedActivities(t *testing.T) {
	op := func(data string) workshop.Operation { return workshop.Operation{Data: json.RawMessage(data)} }
	v := WorkshopView{
		Operations: []workshop.Operation{op(`{"anchor":{"activityId":"a1","boundary":"start"}}`), op(`{}`), {}},
		Audit:      []workshop.Operation{op(`{"review":{"activityId":"a2","decision":"keep"}}`), op(`not json`)},
		Evidence:   []WorkshopEvidence{{ActivityID: "a3", FirstActivityID: "a4"}, {ActivityID: "a5"}},
	}
	got := workshopReferencedActivities(v)
	if want := []string{"a1", "a2", "a4"}; !slices.Equal(got, want) {
		t.Fatalf("referenced %v, want %v", got, want)
	}
}
