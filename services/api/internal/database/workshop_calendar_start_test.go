package database

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Parts taken from stock and mounted in retrospect count their calendar
// interval from that mounting; the preview names the start and the deadline.
func TestWorkshopCalendarIntervalFollowsBackdatedMounting(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	since := now.AddDate(0, 0, -100)
	part := WorkshopRef{Kind: "part", LocalRef: "pads"}
	task := fmt.Sprintf(`{"service":{"task":{"key":"check","name":"Check","zone":"UTC","start":%q,"conditions":[{"metric":"elapsed_days","limit":90}]}}}`, now.Add(-time.Hour).Format(time.RFC3339))
	run := func(changes ...WorkshopChange) (WorkshopPreview, WorkshopResult) {
		t.Helper()
		v, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
		if err != nil {
			t.Fatal(err)
		}
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: v.Revision, Changes: changes}
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return preview, result
	}
	start := now.AddDate(0, 0, -200)
	_, created := run(
		WorkshopChange{Kind: "takeover", At: start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		WorkshopChange{Kind: "create", At: start, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Road"}}`)},
		WorkshopChange{Kind: "create", At: start, Order: 2, Target: part, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		WorkshopChange{Kind: "service", At: now.Add(-time.Hour), Order: 3, Target: part, Data: json.RawMessage(task)},
	)
	pads := workshopPart(created.References["pads"].ID)
	preview, _ := run(WorkshopChange{Kind: "move", At: since, Target: WorkshopRef{Kind: "part", ID: pads.ID},
		Data: fmt.Appendf(nil, `{"moves":[{"partId":%q,"gearId":%q,"slot":"chain"}]}`, pads.ID, created.References["bike"].ID)})
	if len(preview.ServiceImpact) != 1 || preview.ServiceImpact[0].Target != pads {
		t.Fatalf("impact %+v", preview.ServiceImpact)
	}
	y, m, d := since.Date()
	due := time.Date(y, m, d+90, 0, 0, 0, 0, time.UTC)
	before, after := preview.ServiceImpact[0].Before.Tasks[0], preview.ServiceImpact[0].After.Tasks[0]
	if before.State != workshop.Current || after.State != workshop.Overdue || !after.Conditions[0].Since.Equal(since) || !after.DueAt.Equal(due) {
		t.Fatalf("before %+v\nafter %+v", before, after)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Part: pads.ID, Section: "notices"})
	if err != nil || len(v.Notices.Rows) != 1 || v.Notices.Rows[0].State != workshop.Overdue || !v.Notices.Rows[0].DueAt.Equal(due) {
		t.Fatalf("notices %+v %v", v.Notices, err)
	}
}
