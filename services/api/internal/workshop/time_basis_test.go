package workshop

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func TestRecordedElapsedLimitsRunOnMovingTime(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	gear := Target{GearTarget, "bike"}
	event := func(id string, sequence int64, target Target, kind, data string) Operation {
		return Operation{ID: id, RequestID: id, Sequence: sequence, At: at, Kind: kind, Target: target, Data: json.RawMessage(data), Source: "manual", Version: 1}
	}
	catalogData := `{"catalog":{"componentOverrides":{"bike.chain":{"workshop":{"tasks":[{"key":"wax","labels":{"de":"Wachsen"},"conditions":[{"metric":"elapsed_time_s","limit":7200}]}]}}}}}`
	limits := []Operation{
		event("task", 1, gear, "service", `{"service":{"task":{"name":"Inspect","start":"2026-01-01T10:00:00Z","zone":"UTC","conditions":[
			{"metric":"elapsed_time_s","limit":36000,"lead":7200},{"metric":"distance_m","limit":500000},{"metric":"moving_time_s","limit":28800,"lead":3600}]}}}`),
		event("catalog", 2, Target{"account", "owner"}, "catalog", catalogData),
	}
	history := append(limits, event("balance", 3, gear, "opening", `{"balances":{"elapsed_time_s":5000}}`))
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	want := []MaintenanceCondition{{Metric: MovingTimeS, Limit: 28800, Lead: 3600}, {Metric: DistanceM, Limit: 500000}}
	if len(p.Services.Tasks) != 1 || !reflect.DeepEqual(p.Services.Tasks[0].Conditions, want) {
		t.Fatalf("tasks = %+v", p.Services.Tasks)
	}
	suggested := p.Catalog.ComponentOverrides["bike.chain"].Workshop.Tasks[0].Conditions
	if !reflect.DeepEqual(suggested, []catalog.TaskCondition{{Metric: "moving_time_s", Limit: 7200}}) {
		t.Fatalf("suggested conditions = %+v", suggested)
	}
	// A recorded balance is a reading and keeps the metric it was read in.
	if o := p.Openings[gear]; o[ElapsedTimeS].Value != 5000 || len(o) != 1 {
		t.Fatalf("openings = %+v", o)
	}
	for _, op := range history {
		e, err := DecodeEffects(op)
		if err != nil {
			t.Fatal(err)
		}
		if got := e.LimitsElapsedTime(); got != (op.Kind != "opening") {
			t.Errorf("%s limits elapsed time = %v", op.ID, got)
		}
	}
	imported := serviceLedgerFor(t, nil, LegacyServices{Zone: "UTC", Intervals: []LegacyServiceInterval{
		{ID: "old", PartID: "chain", Name: "Check", Metric: ElapsedTimeS, Limit: 3600, Recurring: new(true)}}})
	if c := imported.Tasks[0].Conditions; len(c) != 1 || c[0].Metric != MovingTimeS || c[0].Limit != 3600 {
		t.Fatalf("imported conditions = %+v", c)
	}
}
