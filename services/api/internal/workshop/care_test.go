package workshop

import (
	"testing"
	"time"
)

func TestWorkshopReplayServiceWithCostAndReading(t *testing.T) {
	part := Target{PartTarget, "chain"}
	task := serviceOp(t, 1, "inspect", part, 1, ServiceChange{Task: &TaskDefinition{Name: "Inspect", Zone: "UTC", Start: serviceAt(1), Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 1000}}}}, "")
	series := serviceOp(t, 2, "length", part, 1, ServiceChange{Series: &SeriesDefinition{Name: "Elongation", Key: "chain_elongation", Unit: "%", Direction: Increasing, Limit: new(0.5)}}, "")
	point := serviceOp(t, 3, "reading", part, 2, ServiceChange{Point: &ReadingValue{SeriesID: series.ID, Value: new(0.6)}}, "")
	event := serviceOp(t, 4, "service", part, 3, ServiceChange{Event: &ServiceWork{TaskIDs: []string{task.ID}}}, "")
	posting := costOp(t, 5, "labour", part, CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, Amount: "40", Currency: "EUR", Storage: true, ServiceID: event.ID}}, "")
	ops := []Operation{task, series, point, event, posting}
	p, err := Replay(ops)
	if err != nil {
		t.Fatal(err)
	}
	p.Zone = "UTC"
	view := serviceViewFor(t, p.Services, p, NewUsageIndex(nil, time.UTC))
	if len(view.Tasks) != 1 || view.Tasks[0].LastServiceID != event.ID || len(view.Measurements) != 1 || !view.Measurements[0].Warning || p.Costs.active[posting.ID].Amount != "40" {
		t.Fatalf("inconsistent effects %+v", view)
	}
	// Events can only be cancelled together with a decision about their charge.
	cancel := serviceOp(t, 6, "cancel", part, 6, ServiceChange{}, event.ID)
	if _, err := Replay(append(ops, cancel)); err == nil {
		t.Fatal("cancelled billed event without cost decision")
	}
}
