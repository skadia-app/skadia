package database

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWorkshopCareBatch(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Road"}}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	bike := WorkshopRef{Kind: "gear", ID: result.References["bike"].ID}
	doc, err := db.InsertGearDocument(ctx, &model.GearDocument{UserID: owner, GearID: &bike.ID, DocType: "receipt", OriginalFilename: "bill.pdf", ContentType: "application/pdf", FileSizeBytes: 42})
	if err != nil {
		t.Fatal(err)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: v.Revision, Changes: []WorkshopChange{
		{Kind: "service", Ref: "inspect", At: at, Target: bike, Data: json.RawMessage(`{"service":{"task":{"name":"Inspect","zone":"UTC","start":"` + at.Format(time.RFC3339) + `","conditions":[{"metric":"distance_m","limit":500000}]}}}`)},
		{Kind: "service", Ref: "length", At: at, Target: bike, Order: 1, Data: json.RawMessage(`{"service":{"series":{"name":"Length","key":"length","unit":"mm","direction":"increasing","limit":2}}}`)},
		{Kind: "service", At: at, Target: bike, Order: 2, Data: json.RawMessage(`{"service":{"point":{"seriesId":"length","value":2}}}`)},
		{Kind: "service", Ref: "work", At: at, Target: bike, Order: 3, Data: json.RawMessage(`{"service":{"event":{"taskIds":["inspect"]}}}`)},
		{Kind: "cost", At: at, Target: bike, Order: 4, Data: json.RawMessage(`{"cost":{"receipt":{"id":"` + doc.ID + `"}}}`)},
		{Kind: "cost", At: at, Target: bike, Order: 5, Data: json.RawMessage(`{"cost":{"posting":{"kind":"service","state":"booked","amount":"40","currency":"EUR","payerGearId":"` + bike.ID + `","serviceId":"work","receiptIds":["` + doc.ID + `"]}}}`)},
	}}
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.CostImpact) != 1 || preview.CostImpact[0].After == nil || preview.CostImpact[0].After.Amount != "40" || len(preview.CostImpact[0].After.ReceiptIDs) != 1 {
		t.Fatalf("missing service cost preview: %+v", preview.CostImpact)
	}
	if len(preview.ServiceImpact) == 0 {
		t.Fatal("missing impact")
	}
	r.Digest = preview.Digest
	result, err = db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	s, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: bike.ID, View: "costs", Section: "notices"})
	if err != nil || v.Notices.Counts.Open != 1 || v.Notices.Counts.Parts != 0 || v.Notices.First == nil || v.Notices.First.Name != "Length" || len(v.Gear.Care.Tasks) != 1 || v.Costs == nil || len(v.Costs.Totals) != 1 || v.Costs.Totals[0].Amount != "40" {
		t.Fatalf("today: %v %+v %+v", err, v.Notices, v.Costs)
	}
	past := at.AddDate(0, 0, -2).Format(time.DateOnly)
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: bike.ID, View: "costs", Section: "points", From: past, Through: past})
	if err != nil || len(v.Points) != 0 || v.Counts.Events != 0 || len(v.Costs.Totals) != 0 || v.Notices.Counts.Open != 1 || len(v.Gear.Care.Measurements) != 1 {
		t.Fatalf("period altered today's warning: %v %+v", err, v)
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Maintenance: "measurement"})
	if err != nil || len(v.Items) != 1 || v.Items[0].Notices.First.ID != result.OperationIDs[1] {
		t.Fatalf("missing warning on card: %v %+v", err, v)
	}
	summary, err := db.WorkshopGearCostSummary(ctx, owner, bike.ID)
	if err != nil || summary == nil || summary.TotalCost != 40 || summary.Currency != "EUR" {
		t.Fatalf("legacy cost summary: %+v %v", summary, err)
	}
	db.ReadonlyPool = testdb.OpenReadonly(t)
	alerts, err := db.GetMaintenanceAlerts(ctx, owner, "bike")
	if err != nil || len(alerts) != 1 || alerts[0].IntervalName != "Length" || alerts[0].CurrentValue != 2 || alerts[0].Unit != "mm" || alerts[0].DueOn != "" {
		t.Fatalf("legacy warning: %v %+v", err, alerts)
	}
	page, err := GetGearMaintenance(ctx, db.ReadonlyPool, owner, GearMaintenanceFilter{GearID: bike.ID}, 10, 0, 0)
	if err != nil || page.GearMatches != 1 || page.IntervalsTotal != 2 || page.Overdue != 1 {
		t.Fatalf("maintenance query: %v %+v", err, page)
	}
	l := s.projection.Services
	if len(l.Events) != 1 || len(l.Points) != 1 || l.Events[0].TaskIDs[0] != result.OperationIDs[0] || l.Points[0].SeriesID != result.OperationIDs[1] {
		t.Fatalf("lost bindings: %+v", l)
	}
}

func TestWorkshopComponentServiceReaders(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	part := WorkshopRef{Kind: "part", LocalRef: "p"}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: part, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Spare"}}`)},
		{Kind: "service", Ref: "check", At: at, Order: 2, Target: part, Data: json.RawMessage(`{"service":{"task":{"name":"Inspect","zone":"UTC","start":"` + at.Format(time.RFC3339) + `","conditions":[{"metric":"distance_m","limit":200000}]}}}`)},
		{Kind: "service", Ref: "work", At: at, Order: 3, Target: part, Data: json.RawMessage(`{"service":{"event":{"taskIds":["check"],"description":"Inspection"}}}`)},
		{Kind: "cost", At: at, Order: 4, Target: part, Data: json.RawMessage(`{"cost":{"posting":{"kind":"service","state":"booked","amount":"12.5","currency":"EUR","storage":true,"serviceId":"work"}}}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	id := result.References["p"].ID
	intervals, err := db.ListServiceIntervals(ctx, owner, id)
	if err != nil || len(intervals) != 1 || intervals[0].ID != result.OperationIDs[2] || intervals[0].LastServiceAt == nil || intervals[0].IntervalValue != 200000 {
		t.Errorf("interval: %+v %v", intervals, err)
	}
	events, err := db.ListServiceEvents(ctx, owner, id)
	if err != nil || len(events) != 1 || events[0].IntervalID == nil || *events[0].IntervalID != result.OperationIDs[2] || events[0].Cost == nil || *events[0].Cost != 12.5 || events[0].CreatedAt == "" {
		t.Errorf("event: %+v %v", events, err)
	}
}

// Equipment recorded with its usage so far and a goal counts that usage towards the goal from the first day.
func TestWorkshopGoalCountsOpening(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	since := at.Add(-time.Millisecond).Format(time.RFC3339Nano)
	shoes := WorkshopRef{Kind: "gear", LocalRef: "equipment"}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: shoes, Data: json.RawMessage(`{"identity":{"typeKey":"shoes.running","name":"Shoes"}}`)},
		{Kind: "opening", At: at, Order: 2, Target: shoes, Data: json.RawMessage(`{"balances":{"distance_m":120000}}`)},
		{Kind: "service", At: at, Order: 3, Target: shoes, Data: json.RawMessage(`{"service":{"task":{"name":"Goal","zone":"UTC","oneOff":true,"start":"` + since + `","conditions":[{"metric":"distance_m","limit":700000}]}}}`)},
		{Kind: "share", At: at, Order: 4, Target: shoes, Data: json.RawMessage(`{"since":"` + since + `","balances":{"distance_m":120000}}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{View: "equipment", Gear: result.References["equipment"].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Gear.Care.Tasks) != 1 || len(v.Gear.Care.Tasks[0].Conditions) != 1 {
		t.Fatalf("tasks: %+v", v.Gear.Care.Tasks)
	}
	if c := v.Gear.Care.Tasks[0].Conditions[0]; c.Value != 120000 || c.Minimum != 120000 || c.Limit != 700000 || v.Gear.Care.Tasks[0].State != "current" {
		t.Fatalf("goal: %+v %+v", v.Gear.Care.Tasks[0], c)
	}
}

// The journal must never name an older record the account does not hold: an
// archive with such a reference could not be restored.
func TestWorkshopRefusesUnknownImportedRecords(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Road"}}`)},
		{Kind: "create", At: at, Order: 2, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	bike := WorkshopRef{Kind: "gear", ID: result.References["bike"].ID}
	chain := WorkshopRef{Kind: "part", ID: result.References["chain"].ID}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	task := `"task":{"name":"Inspect","zone":"UTC","start":"` + at.Format(time.RFC3339) + `","conditions":[{"metric":"distance_m","limit":500000}]}`
	posting := `"state":"booked","amount":"40","currency":"EUR","storage":true`
	for _, test := range []struct {
		name, kind, want, data string
		target                 WorkshopRef
	}{
		{"service interval", "service", "unknown imported service", `{"service":{"legacy":{"kind":"gear_service_intervals","id":"` + id + `"},` + task + `}}`, chain},
		{"removed service interval", "service", "unknown imported service", `{"service":{"legacy":{"kind":"gear_service_intervals","id":"` + id + `"}}}`, chain},
		{"service entry", "service", "unknown imported service", `{"service":{"legacy":{"kind":"gear_service_events","id":"` + id + `"},"event":{"description":"Waxed"}}}`, chain},
		{"task of a service entry", "service", "invalid or already completed service task", `{"service":{"event":{"taskIds":["legacy:` + id + `"]}}}`, chain},
		{"purchase", "cost", "unrecognized cost source", `{"cost":{"posting":{"legacy":{"kind":"gear_components","id":"` + id + `"},"kind":"purchase",` + posting + `}}}`, chain},
		{"service cost", "cost", "unrecognized cost source", `{"cost":{"posting":{"legacy":{"kind":"gear_service_events","id":"` + id + `"},"kind":"service","legacyServiceId":"` + id + `",` + posting + `}}}`, chain},
		{"service of a cost", "cost", "incorrect service reference kind", `{"cost":{"posting":{"kind":"service","legacyServiceId":"` + id + `",` + posting + `}}}`, chain},
		{"receipt", "cost", "workshop target not found", `{"cost":{"receipt":{"id":"` + id + `"}}}`, chain},
		{"rotation group", "rotation", "does not match the target", `{"rotation":{"kind":"set","group":{"id":"` + id + `","legacy":true,"position":"chain","memberIds":["` + chain.ID + `"]}}}`, bike},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := db.PreviewWorkshop(ctx, owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: v.Revision,
				Changes: []WorkshopChange{{Kind: test.kind, At: at.Add(time.Minute), Target: test.target, Data: json.RawMessage(test.data)}}})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}
