package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Evidence rows and preview impacts name the activities they list.
func TestWorkshopEvidenceAndImpactNameActivities(t *testing.T) {
	f := newTakeoverFixture(t, mapLayerTestDB(t))
	ctx := t.Context()
	f.exec(t, `UPDATE activities SET title='Morning loop',title_is_manual=true WHERE id=$1`, f.activity)
	untitled := insertActivityForUsageTest(t, f.db, f.owner, f.gear, 5000, 30, 40, 10, 10)
	f.exec(t, `UPDATE activities SET title=NULL,title_auto=NULL,started_at=now()-interval '90 minutes' WHERE id=$1`, untitled)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-3 * time.Hour)
	result := commitWorkshopTest(t, f.db, f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}})
	v, err := f.db.WorkshopView(ctx, f.owner, WorkshopQuery{Gear: f.gear, Section: "evidence"})
	if err != nil || len(v.Evidence) != 2 {
		t.Fatalf("evidence %+v %v", v.Evidence, err)
	}
	titles := map[string]string{}
	for _, e := range v.Evidence {
		titles[e.ActivityID] = e.ActivityTitle
	}
	if titles[f.activity] != "Morning loop" || titles[untitled] != "" {
		t.Fatalf("evidence titles %+v", titles)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "create", At: at.Add(time.Minute), Target: WorkshopRef{Kind: "part", LocalRef: "p"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		{Kind: "move", At: at.Add(time.Minute), Order: 1, Target: WorkshopRef{Kind: "part", LocalRef: "p"}, Data: json.RawMessage(`{"moves":[{"partId":"p","gearId":"` + f.gear + `","slot":"chain"}]}`)},
	}}
	preview, err := f.db.PreviewWorkshop(ctx, f.owner, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.ActivityTitles) != 1 || preview.ActivityTitles[f.activity] != "Morning loop" {
		t.Fatalf("activity titles %+v", preview.ActivityTitles)
	}
	// The commit replans without titles: they are not part of the digest.
	r.Digest = preview.Digest
	result, err = f.db.CommitWorkshop(ctx, f.owner, r)
	if err != nil {
		t.Fatal(err)
	}

	// A change names its reference activity, everything it moves and what it takes back, also where the page
	// that asks shows none of it.
	chain := preview.References["p"].ID
	anchored, err := f.db.PreviewWorkshop(ctx, f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "cancel", At: at.Add(2 * time.Minute), Target: WorkshopRef{Kind: "part", ID: chain}, Supersedes: result.OperationIDs[1], Data: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if name := anchored.Names[chain]; name.Name != "Chain" || name.Number == 0 || anchored.Names[f.gear].Name == "" {
		t.Fatalf("names %+v", anchored.Names)
	}
	if recorded := anchored.Superseded[result.OperationIDs[1]]; recorded.Kind != "move" || len(anchored.Superseded) != 1 {
		t.Fatalf("superseded %+v", anchored.Superseded)
	}
}
