package database

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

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
